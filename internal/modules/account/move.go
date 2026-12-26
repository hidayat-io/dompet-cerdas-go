package account

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	ErrTransactionNotFound = errors.New("transaction not found")
	ErrTransactionChanged  = errors.New("transaction changed while it was being moved")
	ErrCategoryMissing     = errors.New("transaction category no longer exists")
)

// AttachmentStore holds the attachment files. Each file lives in the folder of
// its account, which decides who may open it, so it has to move along.
type AttachmentStore interface {
	// Copy reports false when there is no such file, e.g. one that is still in
	// Firebase Storage.
	Copy(from, to string) (bool, error)
	Delete(path string) error
}

// SetAttachmentStore enables moving attachment files. Without it a moved
// transaction keeps pointing at the original file.
func (s *Service) SetAttachmentStore(store AttachmentStore) {
	s.attachments = store
}

// MovedTransaction describes where a transaction ended up.
type MovedTransaction struct {
	TransactionID   string `json:"transactionId"`
	TargetAccountID string `json:"targetAccountId"`
	CategoryName    string `json:"categoryName,omitempty"`
	CategoryCreated bool   `json:"categoryCreated"`

	target *Context
}

// MoveTransaction moves one transaction to another account of the same user.
//
// Categories belong to an account, so the transaction gets the category with the
// same name and type over there; it is created when missing. The write is one
// Firestore transaction: the record is never in both accounts or in neither.
func (s *Service) MoveTransaction(ctx context.Context, userID, displayName, sourceID, targetID, transactionID string) (*MovedTransaction, error) {
	sourceID, targetID, transactionID = strings.TrimSpace(sourceID), strings.TrimSpace(targetID), strings.TrimSpace(transactionID)
	for _, id := range []string{sourceID, targetID, transactionID} {
		if id == "" || strings.Contains(id, "/") {
			return nil, ErrInvalidArgument
		}
	}

	source, err := s.accountContext(ctx, userID, sourceID)
	if err != nil {
		return nil, err
	}
	target, err := s.accountContext(ctx, userID, targetID)
	if err != nil {
		return nil, err
	}
	if source.TransactionsPath() == target.TransactionsPath() {
		return nil, ErrInvalidArgument
	}

	sourceRef := s.GetTransactionsCollection(source).Doc(transactionID)
	targetRef := s.GetTransactionsCollection(target).Doc(transactionID)
	result := &MovedTransaction{TransactionID: transactionID, TargetAccountID: targetID, target: target}

	snap, err := sourceRef.Get(ctx)
	if status.Code(err) == codes.NotFound {
		// A retry after a lost response: the first attempt already moved it.
		if _, err := targetRef.Get(ctx); err == nil {
			return result, nil
		} else if status.Code(err) != codes.NotFound {
			return nil, err
		}
		return nil, ErrTransactionNotFound
	}
	if err != nil {
		return nil, err
	}
	if !source.CanMutateRecord(stringAt(snap, "createdByUserId")) {
		return nil, ErrPermissionDenied
	}

	oldPath := stringAt(snap, "attachment", "path")
	newPath, err := s.copyAttachment(ctx, source, target, transactionID, oldPath)
	if err != nil {
		return nil, err
	}

	err = s.db.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(sourceRef)
		if status.Code(err) == codes.NotFound {
			return ErrTransactionChanged
		}
		if err != nil {
			return err
		}
		if stringAt(snap, "attachment", "path") != oldPath {
			return ErrTransactionChanged
		}

		categoryID, newCategory, err := s.matchCategory(tx, source, target, stringAt(snap, "categoryId"), result)
		if err != nil {
			return err
		}
		if newCategory != nil {
			newCategory["createdByUserId"] = userID
			if displayName != "" {
				newCategory["createdByName"] = displayName
			} else {
				delete(newCategory, "createdByName")
			}
			if err := tx.Create(s.GetCategoriesCollection(target).Doc(categoryID), newCategory); err != nil {
				return err
			}
		}

		data := snap.Data()
		data["categoryId"] = categoryID
		data["updatedByUserId"] = userID
		if displayName != "" {
			data["updatedByName"] = displayName
		}
		if newPath != "" {
			data["attachment"].(map[string]interface{})["path"] = newPath
		}
		if err := tx.Create(targetRef, data); err != nil {
			return err
		}
		return tx.Delete(sourceRef)
	})
	if err != nil {
		// A commit error can still mean the commit went through. Only throw the
		// copy away once the target is known not to use it.
		if newPath != "" {
			if _, readErr := targetRef.Get(ctx); status.Code(readErr) == codes.NotFound {
				s.deleteAttachment(newPath)
			}
		}
		return nil, err
	}

	if newPath != "" {
		s.deleteAttachment(oldPath)
	}
	return result, nil
}

// accountContext resolves exactly this account. Unlike GetAccountContext it never
// falls back to another one, which would move the record to the wrong place.
func (s *Service) accountContext(ctx context.Context, userID, accountID string) (*Context, error) {
	snap, err := s.db.Collection("users").Doc(userID).Collection("accounts").Doc(accountID).Get(ctx)
	if status.Code(err) == codes.NotFound {
		return nil, ErrAccountNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.contextFromAccount(ctx, userID, snap)
}

// matchCategory returns the id of the matching category in the target account,
// and its data when it still has to be created.
func (s *Service) matchCategory(tx *firestore.Transaction, source, target *Context, categoryID string, result *MovedTransaction) (string, map[string]interface{}, error) {
	if categoryID == "" || strings.Contains(categoryID, "/") {
		return "", nil, ErrCategoryMissing
	}
	snap, err := tx.Get(s.GetCategoriesCollection(source).Doc(categoryID))
	if status.Code(err) == codes.NotFound {
		return "", nil, ErrCategoryMissing
	}
	if err != nil {
		return "", nil, err
	}
	name, kind := strings.TrimSpace(stringAt(snap, "name")), stringAt(snap, "type")

	candidates, err := tx.Documents(s.GetCategoriesCollection(target)).GetAll()
	if err != nil {
		return "", nil, err
	}
	result.CategoryName, result.CategoryCreated = name, false
	for _, candidate := range candidates {
		if stringAt(candidate, "type") == kind && strings.EqualFold(strings.TrimSpace(stringAt(candidate, "name")), name) {
			return candidate.Ref.ID, nil, nil
		}
	}

	result.CategoryCreated = true
	id := s.GetCategoriesCollection(target).NewDoc().ID
	data := snap.Data()
	data["id"] = id
	delete(data, "order") // the position only means something in the old account
	return id, data, nil
}

// copyAttachment copies the file into the target account's folder and returns its
// new path, or "" when there is nothing to move.
func (s *Service) copyAttachment(ctx context.Context, source, target *Context, transactionID, from string) (string, error) {
	if from == "" || s.attachments == nil {
		return "", nil
	}
	allowed, err := s.ownsAttachment(ctx, source, from)
	if err != nil || !allowed {
		return "", err
	}
	to := target.CollectionPath("attachments") + fmt.Sprintf("/%s_%d%s", transactionID, time.Now().UnixNano(), path.Ext(from))
	found, err := s.attachments.Copy(from, to)
	if err != nil {
		return "", fmt.Errorf("copy attachment: %w", err)
	}
	if !found {
		return "", nil
	}
	return to, nil
}

// ownsAttachment reports whether the file belongs to the source account. The path
// is written by the client, so it could name somebody else's file.
func (s *Service) ownsAttachment(ctx context.Context, source *Context, p string) (bool, error) {
	if strings.HasPrefix(p, "users/"+source.UserID+"/accounts/") || strings.HasPrefix(p, source.CollectionPath("attachments")+"/") {
		return true, nil
	}
	if !source.IsShared() {
		return false, nil
	}
	// Files from before the account was shared are still in the owner's folder.
	shared, err := s.db.Collection("sharedAccounts").Doc(source.SharedAccountID).Get(ctx)
	if err != nil {
		return false, err
	}
	owner, origin := stringAt(shared, "ownerUserId"), stringAt(shared, "sourceAccountId")
	return owner != "" && origin != "" && strings.HasPrefix(p, "users/"+owner+"/accounts/"+origin+"/attachments/"), nil
}

func (s *Service) deleteAttachment(p string) {
	if err := s.attachments.Delete(p); err != nil {
		slog.Error("move transaction: attachment left behind", "path", p, "error", err)
	}
}

func stringAt(snap *firestore.DocumentSnapshot, fields ...string) string {
	value, _ := snap.DataAtPath(fields)
	text, _ := value.(string)
	return text
}
