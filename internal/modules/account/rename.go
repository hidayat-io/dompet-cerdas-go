package account

import (
	"context"
	"strings"
	"unicode/utf8"

	"cloud.google.com/go/firestore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxAccountNameLength = 60

// RenameAccount changes the name of an account. A shared account can only be
// renamed by its owner, and the new name reaches every member: each of them
// keeps a copy of it on their own account document.
func (s *Service) RenameAccount(ctx context.Context, userID, accountID, name string) (string, error) {
	accountID = strings.TrimSpace(accountID)
	name = strings.TrimSpace(name)
	if accountID == "" || name == "" || utf8.RuneCountInString(name) > maxAccountNameLength {
		return "", ErrInvalidArgument
	}

	accountRef := s.db.Collection("users").Doc(userID).Collection("accounts").Doc(accountID)
	err := s.db.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(accountRef)
		if status.Code(err) == codes.NotFound {
			return ErrAccountNotFound
		}
		if err != nil {
			return err
		}

		targets := []*firestore.DocumentRef{accountRef}
		value, _ := snap.DataAt("sharedAccountId")
		if sharedID, _ := value.(string); sharedID != "" {
			sharedRef := s.db.Collection("sharedAccounts").Doc(sharedID)
			sharedSnap, err := tx.Get(sharedRef)
			if status.Code(err) == codes.NotFound {
				return ErrAccountNotFound
			}
			if err != nil {
				return err
			}
			if owner, _ := sharedSnap.DataAt("ownerUserId"); owner != userID {
				return ErrPermissionDenied
			}
			targets = append(targets, sharedRef)

			members, err := tx.Documents(sharedRef.Collection("members")).GetAll()
			if err != nil {
				return err
			}
			for _, member := range members {
				if member.Ref.ID == userID {
					continue
				}
				copies, err := tx.Documents(s.db.Collection("users").Doc(member.Ref.ID).Collection("accounts").
					Where("sharedAccountId", "==", sharedID)).GetAll()
				if err != nil {
					return err
				}
				for _, copied := range copies {
					targets = append(targets, copied.Ref)
				}
			}
		}

		now := nowISO()
		for _, ref := range targets {
			if err := tx.Update(ref, []firestore.Update{
				{Path: "name", Value: name},
				{Path: "updatedAt", Value: now},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return name, nil
}
