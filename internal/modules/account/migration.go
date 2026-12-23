package account

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mthidayat/dompet-cerdas-go/internal/domain"
)

var collectionsToCopy = []string{
	CollectionCategories,
	CollectionTransactions,
	CollectionPlans,
	CollectionBudgets,
	CollectionSimulations,
	CollectionDebts,
	CollectionRoutineExpenses,
	CollectionRoutineExpenseRecords,
}

const (
	// migrationTimeout bounds the whole conversion. The work continues when the
	// browser disconnects, so it needs its own deadline.
	migrationTimeout         = 90 * time.Second
	copyBatchSize            = 400
	defaultSharedAccountName = "Keuangan Bersama"
)

// ShareExistingAccount converts a private account into a shared workspace
// (ADR-007) and returns once the switch has actually happened.
//
// The bulk of the data is copied first. One transaction then re-reads the source,
// writes whatever changed since the copy, and points the account at the new
// workspace. The account therefore never refers to an incomplete copy: any error
// before that commit leaves it private with all its data. The private originals
// are kept.
func (s *Service) ShareExistingAccount(ctx context.Context, userID, accountID, accountName, email, displayName string) (*domain.SharedAccount, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, ErrInvalidArgument
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), migrationTimeout)
	defer cancel()

	sourceRef := s.db.Collection("users").Doc(userID).Collection("accounts").Doc(accountID)
	source, err := readShareableAccount(sourceRef.Get(ctx))
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(accountName)
	if name == "" {
		name = strings.TrimSpace(source.Name)
	}
	if name == "" {
		name = defaultSharedAccountName
	}

	targetRef := s.db.Collection("sharedAccounts").NewDoc()
	copied := make(map[string]map[string]time.Time, len(collectionsToCopy))
	for _, collection := range collectionsToCopy {
		if copied[collection], err = s.copyCollection(ctx, sourceRef.Collection(collection), targetRef.Collection(collection)); err != nil {
			s.discardCopy(ctx, targetRef)
			return nil, fmt.Errorf("copy %s: %w", collection, err)
		}
	}

	now := nowISO()
	shared := domain.SharedAccount{
		ID:              targetRef.ID,
		Name:            name,
		OwnerUserID:     userID,
		SourceAccountID: accountID,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.cutOver(ctx, sourceRef, targetRef, shared, copied, email, displayName); err != nil {
		// A commit error can still mean the commit went through. Only throw the
		// copy away once the account is known not to use it.
		current, readErr := sourceRef.Get(ctx)
		if readErr != nil {
			slog.Error("share account: outcome unknown, copy kept", "sharedAccountId", targetRef.ID, "error", err)
			return nil, fmt.Errorf("cut over: %w", err)
		}
		if linked, _ := current.DataAt("sharedAccountId"); linked == targetRef.ID {
			return &shared, nil
		}
		s.discardCopy(ctx, targetRef)
		return nil, fmt.Errorf("cut over: %w", err)
	}
	return &shared, nil
}

type shareableAccount struct {
	Name            string `firestore:"name"`
	SharedAccountID string `firestore:"sharedAccountId"`
}

func readShareableAccount(snap *firestore.DocumentSnapshot, err error) (shareableAccount, error) {
	var data shareableAccount
	if status.Code(err) == codes.NotFound {
		return data, ErrAccountNotFound
	}
	if err != nil {
		return data, err
	}
	if err := snap.DataTo(&data); err != nil {
		return data, err
	}
	if data.SharedAccountID != "" {
		return data, ErrAlreadyShared
	}
	return data, nil
}

// copyCollection copies every document and returns the version of each one, so
// the cutover can tell what changed afterwards.
func (s *Service) copyCollection(ctx context.Context, source, target *firestore.CollectionRef) (map[string]time.Time, error) {
	snaps, err := source.Documents(ctx).GetAll()
	if err != nil {
		return nil, err
	}

	versions := make(map[string]time.Time, len(snaps))
	for start := 0; start < len(snaps); start += copyBatchSize {
		batch := s.db.Batch()
		for _, snap := range snaps[start:min(start+copyBatchSize, len(snaps))] {
			batch.Set(target.Doc(snap.Ref.ID), snap.Data())
			versions[snap.Ref.ID] = snap.UpdateTime
		}
		if _, err := batch.Commit(ctx); err != nil {
			return nil, err
		}
	}
	return versions, nil
}

// cutOver atomically brings the copy up to date and switches the account to it.
func (s *Service) cutOver(
	ctx context.Context,
	sourceRef, targetRef *firestore.DocumentRef,
	shared domain.SharedAccount,
	copied map[string]map[string]time.Time,
	email, displayName string,
) error {
	return s.db.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		// Reads must precede writes in a Firestore transaction.
		if _, err := readShareableAccount(tx.Get(sourceRef)); err != nil {
			return err
		}

		var writes []func() error
		for _, collection := range collectionsToCopy {
			snaps, err := tx.Documents(sourceRef.Collection(collection)).GetAll()
			if err != nil {
				return err
			}
			target := targetRef.Collection(collection)
			present := make(map[string]bool, len(snaps))
			for _, snap := range snaps {
				present[snap.Ref.ID] = true
				if version, ok := copied[collection][snap.Ref.ID]; ok && version.Equal(snap.UpdateTime) {
					continue
				}
				writes = append(writes, func() error { return tx.Set(target.Doc(snap.Ref.ID), snap.Data()) })
			}
			for id := range copied[collection] {
				if !present[id] {
					writes = append(writes, func() error { return tx.Delete(target.Doc(id)) })
				}
			}
		}
		for _, write := range writes {
			if err := write(); err != nil {
				return err
			}
		}

		return errors.Join(
			tx.Set(targetRef, map[string]interface{}{
				"name":                shared.Name,
				"ownerUserId":         shared.OwnerUserID,
				"sourceAccountId":     shared.SourceAccountID,
				"inviteCode":          nil,
				"inviteCodeUpdatedAt": nil,
				"createdAt":           shared.CreatedAt,
				"updatedAt":           shared.UpdatedAt,
			}),
			tx.Set(targetRef.Collection("members").Doc(shared.OwnerUserID),
				memberData(shared.OwnerUserID, string(domain.AccountRoleOwner), email, displayName, shared.CreatedAt, shared.UpdatedAt)),
			tx.Update(sourceRef, []firestore.Update{
				{Path: "sharedAccountId", Value: targetRef.ID},
				{Path: "role", Value: string(domain.AccountRoleOwner)},
				{Path: "ownerUserId", Value: shared.OwnerUserID},
				{Path: "migrated", Value: true},
				{Path: "updatedAt", Value: shared.UpdatedAt},
			}),
			tx.Set(s.db.Collection("users").Doc(shared.OwnerUserID), map[string]interface{}{
				"activeAccountId": shared.SourceAccountID,
				"updatedAt":       shared.UpdatedAt,
			}, firestore.MergeAll),
		)
	})
}

// discardCopy removes a copy no account points to. Failing here loses nothing:
// the originals are intact and the leftovers are unreachable.
func (s *Service) discardCopy(ctx context.Context, targetRef *firestore.DocumentRef) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for _, collection := range collectionsToCopy {
		if err := deleteCollection(ctx, s.db, targetRef.Collection(collection)); err != nil {
			slog.Warn("share account: failed to discard partial copy", "sharedAccountId", targetRef.ID, "collection", collection, "error", err)
		}
	}
}
