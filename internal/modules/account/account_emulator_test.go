package account

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/firestore"

	"github.com/mthidayat/dompet-cerdas-go/internal/shared/firestoretest"
)

type docs = map[string]map[string]any

func seedPrivateAccount(t *testing.T, db *firestore.Client, transactions int) {
	t.Helper()
	seed := docs{
		"users/u1":                                 {"activeAccountId": "a1"},
		"users/u1/accounts/a1":                     {"name": "Keluarga", "createdAt": "2026-01-01"},
		"users/u1/accounts/a1/categories/c1":       {"name": "Makan", "type": "EXPENSE"},
		"users/u1/accounts/a1/routine_expenses/r1": {"name": "Listrik"},
	}
	for i := range transactions {
		seed[fmt.Sprintf("users/u1/accounts/a1/transactions/t%d", i)] = map[string]any{"amount": i + 1}
	}
	firestoretest.Seed(t, db, seed)
}

func count(t *testing.T, db *firestore.Client, path string) int {
	t.Helper()
	snaps, err := db.Collection(path).Documents(context.Background()).GetAll()
	if err != nil {
		t.Fatal(err)
	}
	return len(snaps)
}

func field(t *testing.T, db *firestore.Client, path, name string) any {
	t.Helper()
	snap, err := db.Doc(path).Get(context.Background())
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	value, _ := snap.DataAt(name)
	return value
}

func TestShareExistingAccount_MovesEverythingBeforeReturning(t *testing.T) {
	db := firestoretest.New(t, nil)
	seedPrivateAccount(t, db, 3)

	shared, err := NewService(db).ShareExistingAccount(context.Background(), "u1", "a1", "", "a@b.c", "Budi")
	if err != nil {
		t.Fatal(err)
	}

	base := "sharedAccounts/" + shared.ID
	if got := count(t, db, base+"/transactions"); got != 3 {
		t.Errorf("transactions = %d, want 3", got)
	}
	if got := count(t, db, base+"/routine_expenses"); got != 1 {
		t.Errorf("routine_expenses = %d, want 1", got)
	}
	if got := field(t, db, "users/u1/accounts/a1", "sharedAccountId"); got != shared.ID {
		t.Errorf("account points to %v, want %s", got, shared.ID)
	}
	if got := field(t, db, "users/u1/accounts/a1", "role"); got != "OWNER" {
		t.Errorf("role = %v, want OWNER", got)
	}
	if got := field(t, db, base, "name"); got != "Keluarga" {
		t.Errorf("workspace name = %v, want the account's own name", got)
	}
	if got := field(t, db, base+"/members/u1", "displayName"); got != "Budi" {
		t.Errorf("owner displayName = %v", got)
	}
	if got := count(t, db, "users/u1/accounts/a1/transactions"); got != 3 {
		t.Errorf("private originals = %d, want 3 kept", got)
	}
}

// A failure at any point must leave the account private and complete, and must
// be reported.
func TestShareExistingAccount_FailureKeepsAccountPrivate(t *testing.T) {
	failWhen := func(match func(path string) bool) func([]string) error {
		return func(paths []string) error {
			for _, path := range paths {
				if match(path) {
					return firestoretest.Unavailable
				}
			}
			return nil
		}
	}
	isCopiedTransaction := func(path string) bool {
		return strings.HasPrefix(path, "sharedAccounts/") && strings.Contains(path, "/transactions/")
	}

	tests := map[string]firestoretest.Faults{
		"copy write": {Commit: failWhen(isCopiedTransaction)},
		"copy read":  {Read: failWhen(func(path string) bool { return path == "users/u1/accounts/a1/transactions" })},
		"cutover":    {Commit: failWhen(func(path string) bool { return path == "users/u1/accounts/a1" })},
	}
	for name, faults := range tests {
		t.Run(name, func(t *testing.T) {
			active := &firestoretest.Faults{}
			db := firestoretest.New(t, active)
			seedPrivateAccount(t, db, 3)
			*active = faults

			_, err := NewService(db).ShareExistingAccount(context.Background(), "u1", "a1", "", "", "")
			*active = firestoretest.Faults{}
			if err == nil {
				t.Fatal("want an error")
			}

			if got := field(t, db, "users/u1/accounts/a1", "sharedAccountId"); got != nil {
				t.Errorf("account switched to %v despite the failure", got)
			}
			if got := count(t, db, "sharedAccounts"); got != 0 {
				t.Errorf("sharedAccounts = %d, want 0", got)
			}
			leftovers, err := db.CollectionGroup("routine_expenses").Documents(context.Background()).GetAll()
			if err != nil || len(leftovers) != 1 {
				t.Errorf("routine_expenses = %d (err %v), want only the private one", len(leftovers), err)
			}
		})
	}
}

// Changes made while the copy runs must follow the account to the workspace.
func TestShareExistingAccount_ChangesDuringCopyAreNotLost(t *testing.T) {
	faults := &firestoretest.Faults{}
	db := firestoretest.New(t, faults)
	seedPrivateAccount(t, db, 3)

	var once sync.Once
	faults.Commit = func(paths []string) error {
		// The transactions have been read by now but the account is not switched.
		if strings.Contains(paths[0], "/routine_expenses/") && strings.HasPrefix(paths[0], "sharedAccounts/") {
			once.Do(func() {
				ctx, source := context.Background(), db.Collection("users/u1/accounts/a1/transactions")
				if _, err := source.Doc("baru").Set(ctx, map[string]any{"amount": 99}); err != nil {
					t.Error(err)
				}
				if _, err := source.Doc("t0").Set(ctx, map[string]any{"amount": 500}); err != nil {
					t.Error(err)
				}
				if _, err := source.Doc("t1").Delete(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		return nil
	}

	shared, err := NewService(db).ShareExistingAccount(context.Background(), "u1", "a1", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	base := "sharedAccounts/" + shared.ID + "/transactions"
	if got := count(t, db, base); got != 3 {
		t.Errorf("transactions = %d, want 3 (t0, t2, baru)", got)
	}
	if got := field(t, db, base+"/baru", "amount"); got != int64(99) {
		t.Errorf("baru = %v", got)
	}
	if got := field(t, db, base+"/t0", "amount"); got != int64(500) {
		t.Errorf("t0 = %v, want the edited value", got)
	}
}

func TestShareExistingAccount_Rejections(t *testing.T) {
	db := firestoretest.New(t, nil)
	seedPrivateAccount(t, db, 1)
	service := NewService(db)

	if _, err := service.ShareExistingAccount(context.Background(), "u1", "tidak-ada", "", "", ""); !errors.Is(err, ErrAccountNotFound) {
		t.Errorf("missing account: err = %v", err)
	}

	// Klik dobel: hanya satu workspace yang boleh terbentuk.
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := range results {
		wg.Go(func() {
			_, results[i] = service.ShareExistingAccount(context.Background(), "u1", "a1", "", "", "")
		})
	}
	wg.Wait()
	succeeded := 0
	for _, err := range results {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrAlreadyShared) {
			t.Errorf("err = %v, want ErrAlreadyShared", err)
		}
	}
	if succeeded != 1 || count(t, db, "sharedAccounts") != 1 {
		t.Errorf("succeeded = %d, workspaces = %d, want 1 and 1", succeeded, count(t, db, "sharedAccounts"))
	}
}

func TestGetAccountContext(t *testing.T) {
	faults := &firestoretest.Faults{}
	db := firestoretest.New(t, faults)
	firestoretest.Seed(t, db, docs{
		"users/u1":                          {"activeAccountId": "a2"},
		"users/u1/accounts/a1":              {"name": "Lama", "createdAt": "2026-01-01"},
		"users/u1/accounts/a2":              {"name": "Aktif", "createdAt": "2026-02-01"},
		"users/u1/accounts/palsu":           {"name": "Palsu", "sharedAccountId": "s1", "role": "OWNER"},
		"users/lama":                        {"categoriesSeeded": true},
		"users/hilang":                      {"activeAccountId": "sudah-dihapus"},
		"users/hilang/accounts/a9":          {"name": "Sisa"},
		"users/pemilik/accounts/p1":         {"name": "Bersama", "sharedAccountId": "s1"},
		"users/anggota/accounts/m1":         {"name": "Bersama", "sharedAccountId": "s1", "role": "OWNER"},
		"sharedAccounts/s1":                 {"ownerUserId": "pemilik"},
		"sharedAccounts/s1/members/anggota": {"role": "MEMBER"},
	})
	service := NewService(db)

	tests := []struct {
		name, user, preferred string
		account, shared, role string
		legacy                bool
		err                   error
	}{
		{name: "preferred", user: "u1", preferred: "a1", account: "a1"},
		{name: "active", user: "u1", account: "a2"},
		{name: "deleted preferred falls back to active", user: "u1", preferred: "x", account: "a2"},
		{name: "deleted active falls back to an existing account", user: "hilang", account: "a9"},
		{name: "user without accounts is legacy", user: "lama", legacy: true},
		{name: "unknown user is legacy", user: "baru", legacy: true},
		{name: "owner without stored role", user: "pemilik", preferred: "p1", account: "p1", shared: "s1", role: "OWNER"},
		{name: "member cannot promote themselves", user: "anggota", preferred: "m1", account: "m1", shared: "s1", role: "MEMBER"},
		{name: "forged stub is refused", user: "u1", preferred: "palsu", err: ErrPermissionDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ac, err := service.GetAccountContext(context.Background(), tt.user, tt.preferred)
			if tt.err != nil {
				if !errors.Is(err, tt.err) {
					t.Fatalf("err = %v, want %v", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ac.AccountID != tt.account || ac.SharedAccountID != tt.shared || ac.Role != tt.role || ac.UsesLegacyPaths != tt.legacy {
				t.Errorf("got %+v", ac)
			}
		})
	}

	// Firestore bermasalah tidak boleh dianggap "akun lama".
	for _, path := range []string{"users/u1", "users/u1/accounts/a2"} {
		faults.Read = func(paths []string) error {
			if paths[0] == path {
				return firestoretest.Unavailable
			}
			return nil
		}
		if ac, err := service.GetAccountContext(context.Background(), "u1", ""); err == nil {
			t.Errorf("read of %s failed but context = %+v", path, ac)
		}
	}
}

func TestCreateSharedInviteCode_OnlyRealOwner(t *testing.T) {
	db := firestoretest.New(t, nil)
	firestoretest.Seed(t, db, docs{
		"users/pemilik/accounts/p1":         {"sharedAccountId": "s1"},
		"users/anggota/accounts/m1":         {"sharedAccountId": "s1", "role": "OWNER"},
		"sharedAccounts/s1":                 {"ownerUserId": "pemilik"},
		"sharedAccounts/s1/members/anggota": {"role": "MEMBER"},
	})
	service := NewService(db)
	if _, err := service.CreateSharedInviteCode(context.Background(), "anggota", "m1"); !errors.Is(err, ErrPermissionDenied) {
		t.Errorf("member with forged role: err = %v, want ErrPermissionDenied", err)
	}
	if _, err := service.CreateSharedInviteCode(context.Background(), "pemilik", "p1"); err != nil {
		t.Errorf("owner: %v", err)
	}
}

func TestRemoveSharedAccountAccess(t *testing.T) {
	seed := func(t *testing.T, faults *firestoretest.Faults) (*Service, *firestore.Client) {
		db := firestoretest.New(t, faults)
		firestoretest.Seed(t, db, map[string]map[string]any{
			"users/u1":                         {"activeAccountId": "a2"},
			"users/u1/telegram_link/main":      {"defaultAccountId": "a2"},
			"users/u1/accounts/a1":             {"name": "Pribadi"},
			"users/u1/accounts/a2":             {"name": "Keluarga", "sharedAccountId": "s1"},
			"sharedAccounts/s1":                {"ownerUserId": "u1"},
			"sharedAccounts/s1/members/u1":     {"role": "OWNER"},
			"sharedAccounts/s1/categories/c1":  {"name": "Makan"},
			"sharedAccounts/s1/transactions/1": {"amount": 1},
		})
		return NewService(db), db
	}
	ctx := context.Background()

	t.Run("owner deletes", func(t *testing.T) {
		s, db := seed(t, nil)
		result, err := s.RemoveSharedAccountAccess(ctx, "u1", "a2")
		if err != nil || result["action"] != "DELETED" {
			t.Fatalf("result = %v, err = %v", result, err)
		}
		if got := field(t, db, "users/u1", "activeAccountId"); got != "a1" {
			t.Errorf("activeAccountId = %v", got)
		}
		if got := field(t, db, "users/u1/telegram_link/main", "defaultAccountId"); got != "a1" {
			t.Errorf("defaultAccountId = %v", got)
		}
		for _, path := range []string{"sharedAccounts", "sharedAccounts/s1/members", "sharedAccounts/s1/categories", "sharedAccounts/s1/transactions"} {
			if n := count(t, db, path); n != 0 {
				t.Errorf("%s still has %d documents", path, n)
			}
		}
	})

	t.Run("failure can be retried", func(t *testing.T) {
		faults := &firestoretest.Faults{}
		s, db := seed(t, faults)
		faults.Commit = func([]string) error { return firestoretest.Unavailable }
		_, err := s.RemoveSharedAccountAccess(ctx, "u1", "a2")
		faults.Commit = nil
		if err == nil {
			t.Fatal("want an error")
		}
		if n := count(t, db, "sharedAccounts/s1/members"); n != 1 {
			t.Errorf("members = %d after a failure, want 1", n)
		}
		if _, err := s.RemoveSharedAccountAccess(ctx, "u1", "a2"); err != nil {
			t.Errorf("retry: %v", err)
		}
	})

	t.Run("member leaves", func(t *testing.T) {
		s, db := seed(t, nil)
		firestoretest.Seed(t, db, map[string]map[string]any{
			"sharedAccounts/s1/members/u2": {"role": "MEMBER"},
			"users/u2/accounts/b1":         {"name": "Pribadi"},
			"users/u2/accounts/b2":         {"name": "Keluarga", "sharedAccountId": "s1"},
		})
		if _, err := s.RemoveSharedAccountAccess(ctx, "u1", "a2"); !errors.Is(err, ErrMembersStillPresent) {
			t.Errorf("owner with members: err = %v", err)
		}
		if _, err := s.RemoveSharedAccountAccess(ctx, "u2", "b2"); err != nil {
			t.Fatal(err)
		}
		if got := count(t, db, "sharedAccounts/s1/members"); got != 1 {
			t.Errorf("members = %d, want 1", got)
		}
		if got := count(t, db, "sharedAccounts/s1/transactions"); got != 1 {
			t.Errorf("transactions = %d, want 1", got)
		}
	})
}

func TestGetCreatorName(t *testing.T) {
	db := firestoretest.New(t, nil)
	firestoretest.Seed(t, db, map[string]map[string]any{
		"sharedAccounts/s1/members/u1": {"displayName": "Budi Santoso"},
		"users/u1/telegram_link/main":  {"firstName": "Budi"},
	})
	repo := NewRepository(db, NewService(db))
	shared := &Context{UserID: "u1", AccountID: "a2", SharedAccountID: "s1"}

	for _, tt := range []struct {
		ac   *Context
		user string
		want string
	}{
		{shared, "u1", "Budi Santoso"},
		{&Context{UserID: "u1", AccountID: "a1"}, "u1", "Budi"},
		{shared, "u9", CreatorNameFallback},
	} {
		if got := repo.GetCreatorName(context.Background(), tt.ac, tt.user); got != tt.want {
			t.Errorf("GetCreatorName(%s) = %q, want %q", tt.user, got, tt.want)
		}
	}
}

func TestJoinSharedAccountByCode_KeepsActiveAccount(t *testing.T) {
	db := firestoretest.New(t, nil)
	firestoretest.Seed(t, db, docs{
		"sharedAccounts/s1":    {"name": "YPP", "ownerUserId": "u1", "inviteCode": "ABCD2345"},
		"users/u2":             {"activeAccountId": "b1"},
		"users/u2/accounts/b1": {"name": "Keluarga"},
		"users/baru":           {"name": "belum punya akun"},
	})
	s := NewService(db)
	for user, want := range map[string]string{"u2": "b1", "baru": ""} {
		result, err := s.JoinSharedAccountByCode(context.Background(), user, "ABCD2345", "", "Budi")
		if err != nil {
			t.Fatal(err)
		}
		if want == "" {
			want = result["accountId"].(string)
		}
		if got := field(t, db, "users/"+user, "activeAccountId"); got != want {
			t.Errorf("%s: activeAccountId = %v, want %v", user, got, want)
		}
	}
}

func TestRenameAccount(t *testing.T) {
	db := firestoretest.New(t, nil)
	firestoretest.Seed(t, db, docs{
		"users/u1/accounts/a1":         {"name": "Pribadi", "createdAt": "2026-01-01"},
		"users/u1/accounts/a2":         {"name": "YPP", "sharedAccountId": "s1"},
		"sharedAccounts/s1":            {"name": "Keuangan Bersama", "ownerUserId": "u1", "inviteCode": "X"},
		"sharedAccounts/s1/members/u1": {"role": "OWNER"},
		"sharedAccounts/s1/members/u2": {"role": "MEMBER"},
		"users/u2/accounts/b1":         {"name": "Pribadi"},
		// The role here is writable by the client and must not be trusted.
		"users/u2/accounts/b2": {"name": "Keuangan Bersama", "sharedAccountId": "s1", "role": "OWNER"},
	})
	s := NewService(db)
	ctx := context.Background()

	for _, tt := range []struct {
		user, account, name string
		want                error
	}{
		{"u1", "a1", "  ", ErrInvalidArgument},
		{"u1", "a1", strings.Repeat("a", 61), ErrInvalidArgument},
		{"u1", "tidak-ada", "Baru", ErrAccountNotFound},
		{"u2", "b2", "Dibajak", ErrPermissionDenied},
	} {
		if _, err := s.RenameAccount(ctx, tt.user, tt.account, tt.name); !errors.Is(err, tt.want) {
			t.Errorf("%s/%s %q: err = %v, want %v", tt.user, tt.account, tt.name, err, tt.want)
		}
	}

	if _, err := s.RenameAccount(ctx, "u1", "a1", " Harian "); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameAccount(ctx, "u1", "a2", "Yayasan"); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"users/u1/accounts/a1": "Harian",
		"users/u1/accounts/a2": "Yayasan",
		"sharedAccounts/s1":    "Yayasan",
		"users/u2/accounts/b2": "Yayasan",
		"users/u2/accounts/b1": "Pribadi",
	} {
		if got := field(t, db, path, "name"); got != want {
			t.Errorf("%s = %v, want %v", path, got, want)
		}
	}
	if got := field(t, db, "sharedAccounts/s1", "inviteCode"); got != "X" {
		t.Errorf("other fields were lost: inviteCode = %v", got)
	}
}
