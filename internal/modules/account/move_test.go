package account

import (
	"context"
	"errors"
	"strings"
	"testing"

	"cloud.google.com/go/firestore"

	"github.com/mthidayat/dompet-cerdas-go/internal/shared/firestoretest"
)

type fakeFiles map[string]bool

func (f fakeFiles) Copy(from, to string) (bool, error) {
	if !f[from] {
		return false, nil
	}
	f[to] = true
	return true, nil
}

func (f fakeFiles) Delete(p string) error {
	delete(f, p)
	return nil
}

func seedMove(t *testing.T, db *firestore.Client) {
	t.Helper()
	tx := func(category, creator, file string) map[string]any {
		data := map[string]any{"amount": 65000, "date": "2026-12-23", "description": "Kopi", "categoryId": category,
			"createdByUserId": creator, "createdAt": "2026-12-23T04:00:00Z"}
		if file != "" {
			data["attachment"] = map[string]any{"path": file, "url": "", "type": "image", "name": "struk.jpg", "size": 10}
		}
		return data
	}
	firestoretest.Seed(t, db, docs{
		// a2 and b2 are the same shared account, owned by u1.
		"users/u1/accounts/a1":            {"name": "Pribadi"},
		"users/u1/accounts/a2":            {"name": "YPP", "sharedAccountId": "s1"},
		"users/u1/accounts/a3":            {"name": "YPP lagi", "sharedAccountId": "s1"},
		"users/u1/accounts/palsu":         {"name": "Palsu", "sharedAccountId": "s2", "role": "OWNER"},
		"users/u2/accounts/b1":            {"name": "Pribadi"},
		"users/u2/accounts/b2":            {"name": "YPP", "sharedAccountId": "s1", "role": "OWNER"},
		"sharedAccounts/s1":               {"name": "YPP", "ownerUserId": "u1", "sourceAccountId": "a2"},
		"sharedAccounts/s1/members/u2":    {"role": "MEMBER"},
		"sharedAccounts/s2":               {"name": "Orang lain", "ownerUserId": "u9"},
		"sharedAccounts/s1/categories/k1": {"name": "Gaji", "type": "EXPENSE"},
		"sharedAccounts/s1/categories/k2": {"name": " makan ", "type": "EXPENSE"},
		"sharedAccounts/s1/categories/k3": {"name": "Makan", "type": "INCOME"},

		"users/u1/accounts/a1/categories/k1":            {"id": "k1", "name": "Makan", "type": "EXPENSE", "icon": "Utensils", "color": "#111111", "order": 4},
		"users/u1/accounts/a1/categories/k9":            {"id": "k9", "name": "Hobi", "type": "EXPENSE", "icon": "Bike", "color": "#222222", "order": 7},
		"users/u1/accounts/a1/transactions/sama":        tx("k1", "u1", "users/u1/accounts/a1/attachments/x.jpg"),
		"users/u1/accounts/a1/transactions/baru":        tx("k9", "u1", ""),
		"users/u1/accounts/a1/transactions/hilang":      tx("terhapus", "u1", ""),
		"users/u1/accounts/a1/transactions/curian":      tx("k1", "u1", "users/u9/accounts/z/attachments/rahasia.jpg"),
		"users/u1/accounts/a1/transactions/lama":        tx("k1", "u1", "users/u1/accounts/a1/attachments/di-firebase.jpg"),
		"sharedAccounts/s1/transactions/milik-u1":       tx("k2", "u1", "users/u1/accounts/a2/attachments/sebelum-dibagikan.jpg"),
		"sharedAccounts/s1/transactions/milik-u2":       tx("k2", "u2", "users/u1/accounts/a2/attachments/ikut-lama.jpg"),
		"sharedAccounts/s1/transactions/bertabrakan":    tx("k2", "u1", ""),
		"users/u1/accounts/a1/transactions/bertabrakan": tx("k1", "u1", ""),
	})
}

func exists(t *testing.T, db *firestore.Client, path string) bool {
	t.Helper()
	snaps, err := db.GetAll(context.Background(), []*firestore.DocumentRef{db.Doc(path)})
	if err != nil {
		t.Fatal(err)
	}
	return snaps[0].Exists()
}

func attachmentPath(t *testing.T, db *firestore.Client, path string) string {
	t.Helper()
	snap, err := db.Doc(path).Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return stringAt(snap, "attachment", "path")
}

func TestMoveTransaction_UsesTheTargetsOwnCategoryAndTakesTheFileAlong(t *testing.T) {
	db := firestoretest.New(t, nil)
	seedMove(t, db)
	files := fakeFiles{"users/u1/accounts/a1/attachments/x.jpg": true}
	s := NewService(db)
	s.SetAttachmentStore(files)

	moved, err := s.MoveTransaction(context.Background(), "u1", "Budi", "a1", "a2", "sama")
	if err != nil {
		t.Fatal(err)
	}
	const target = "sharedAccounts/s1/transactions/sama"
	if exists(t, db, "users/u1/accounts/a1/transactions/sama") {
		t.Error("the transaction is still in the old account")
	}
	// k1 exists over there too, but it is another category.
	for name, want := range map[string]any{"categoryId": "k2", "amount": int64(65000), "date": "2026-12-23", "description": "Kopi",
		"createdByUserId": "u1", "createdAt": "2026-12-23T04:00:00Z", "updatedByUserId": "u1", "updatedByName": "Budi"} {
		if got := field(t, db, target, name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	if moved.CategoryCreated || count(t, db, "sharedAccounts/s1/categories") != 3 {
		t.Error("a category was created although a matching one exists")
	}
	p := attachmentPath(t, db, target)
	if !strings.HasPrefix(p, "sharedAccounts/s1/attachments/") || !strings.HasSuffix(p, ".jpg") {
		t.Errorf("attachment path = %q, want it in the shared folder", p)
	}
	if len(files) != 1 || !files[p] {
		t.Errorf("files = %v, want only %q", files, p)
	}

	// The response got lost and the app tries again.
	if _, err := s.MoveTransaction(context.Background(), "u1", "Budi", "a1", "a2", "sama"); err != nil {
		t.Errorf("retry: %v", err)
	}
}

func TestMoveTransaction_CreatesMissingCategory(t *testing.T) {
	db := firestoretest.New(t, nil)
	seedMove(t, db)
	moved, err := NewService(db).MoveTransaction(context.Background(), "u1", "Budi", "a1", "a2", "baru")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := field(t, db, "sharedAccounts/s1/transactions/baru", "categoryId").(string)
	category := "sharedAccounts/s1/categories/" + id
	for name, want := range map[string]any{"id": id, "name": "Hobi", "type": "EXPENSE", "icon": "Bike", "color": "#222222",
		"order": nil, "createdByUserId": "u1", "createdByName": "Budi"} {
		if got := field(t, db, category, name); got != want {
			t.Errorf("category %s = %v, want %v", name, got, want)
		}
	}
	if !moved.CategoryCreated || moved.CategoryName != "Hobi" {
		t.Errorf("result = %+v, want the created category reported", moved)
	}
}

func TestMoveTransaction_Attachments(t *testing.T) {
	for _, tt := range []struct {
		name, user, from, to, id string
		wantMoved                bool
	}{
		{"file of a stranger is not touched", "u1", "a1", "a2", "curian", false},
		{"a file that is not on this server keeps its path", "u1", "a1", "a2", "lama", false},
		{"file from before sharing moved by the owner", "u1", "a2", "a1", "milik-u1", true},
		{"file from before sharing moved by a member", "u2", "b2", "b1", "milik-u2", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := firestoretest.New(t, nil)
			seedMove(t, db)
			files := fakeFiles{
				"users/u9/accounts/z/attachments/rahasia.jpg":            true,
				"users/u1/accounts/a2/attachments/sebelum-dibagikan.jpg": true,
				"users/u1/accounts/a2/attachments/ikut-lama.jpg":         true,
			}
			s := NewService(db)
			s.SetAttachmentStore(files)
			source, target := "users/"+tt.user+"/accounts/"+tt.from, "users/"+tt.user+"/accounts/"+tt.to
			if tt.from == "a2" || tt.from == "b2" {
				source = "sharedAccounts/s1"
			} else {
				target = "sharedAccounts/s1"
			}
			before := attachmentPath(t, db, source+"/transactions/"+tt.id)
			had := files[before]
			if _, err := s.MoveTransaction(context.Background(), tt.user, "Budi", tt.from, tt.to, tt.id); err != nil {
				t.Fatal(err)
			}
			after := attachmentPath(t, db, target+"/transactions/"+tt.id)
			if tt.wantMoved {
				if !strings.HasPrefix(after, target+"/attachments/") || !files[after] || files[before] {
					t.Errorf("path = %q, files = %v, want the file moved", after, files)
				}
			} else if after != before || files[before] != had || len(files) != 3 {
				t.Errorf("path = %q, files = %v, want everything unchanged", after, files)
			}
		})
	}
}

func TestMoveTransaction_Rejections(t *testing.T) {
	db := firestoretest.New(t, nil)
	seedMove(t, db)
	s := NewService(db)
	for _, tt := range []struct {
		name, user, from, to, id string
		want                     error
	}{
		{"same account", "u1", "a1", "a1", "sama", ErrInvalidArgument},
		{"same shared account", "u1", "a2", "a3", "milik-u1", ErrInvalidArgument},
		{"empty id", "u1", "a1", "a2", " ", ErrInvalidArgument},
		{"nested path", "u1", "a1", "a2", "sama/x/y", ErrInvalidArgument},
		{"unknown target", "u1", "a1", "tidak-ada", "sama", ErrAccountNotFound},
		{"unknown source", "u1", "tidak-ada", "a2", "sama", ErrAccountNotFound},
		{"target of strangers", "u1", "a1", "palsu", "sama", ErrPermissionDenied},
		{"source of strangers", "u1", "palsu", "a1", "sama", ErrPermissionDenied},
		{"member moves somebody else's record", "u2", "b2", "b1", "milik-u1", ErrPermissionDenied},
		{"unknown transaction", "u1", "a1", "a2", "tidak-ada", ErrTransactionNotFound},
		{"deleted category", "u1", "a1", "a2", "hilang", ErrCategoryMissing},
	} {
		if _, err := s.MoveTransaction(context.Background(), tt.user, "", tt.from, tt.to, tt.id); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
	// An id that is taken over there must not overwrite that record.
	if _, err := s.MoveTransaction(context.Background(), "u1", "", "a1", "a2", "bertabrakan"); err == nil {
		t.Error("id collision: want an error")
	}
	if got := count(t, db, "users/u1/accounts/a1/transactions"); got != 6 {
		t.Errorf("source has %d transactions, want all 6", got)
	}
	if got := count(t, db, "sharedAccounts/s1/transactions"); got != 3 {
		t.Errorf("target has %d transactions, want the original 3", got)
	}
}

func TestMoveTransaction_FailedWriteKeepsTransactionAndFile(t *testing.T) {
	fail := false
	db := firestoretest.New(t, &firestoretest.Faults{Commit: func(paths []string) error {
		if fail {
			return firestoretest.Unavailable
		}
		return nil
	}})
	seedMove(t, db)
	const file = "users/u1/accounts/a1/attachments/x.jpg"
	files := fakeFiles{file: true}
	s := NewService(db)
	s.SetAttachmentStore(files)

	fail = true
	if _, err := s.MoveTransaction(context.Background(), "u1", "", "a1", "a2", "sama"); err == nil {
		t.Fatal("want an error")
	}
	if got := attachmentPath(t, db, "users/u1/accounts/a1/transactions/sama"); got != file {
		t.Errorf("attachment path = %q, want it unchanged", got)
	}
	if exists(t, db, "sharedAccounts/s1/transactions/sama") {
		t.Error("the transaction reached the target")
	}
	if len(files) != 1 || !files[file] {
		t.Errorf("files = %v, want only the original", files)
	}
}
