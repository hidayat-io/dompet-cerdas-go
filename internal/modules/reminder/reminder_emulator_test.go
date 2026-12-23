package reminder

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mthidayat/dompet-cerdas-go/internal/modules/account"
	"github.com/mthidayat/dompet-cerdas-go/internal/modules/telegram/botapi"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/datetime"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/firestoretest"
)

type docs = map[string]map[string]any

// newTestManager returns a manager and the texts it sends. down makes Telegram
// refuse every message.
func newTestManager(t *testing.T, seed docs) (cm *CronManager, sent *[]string, down *bool) {
	db := firestoretest.New(t, nil)
	firestoretest.Seed(t, db, seed)
	sent, down = &[]string{}, new(bool)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *down {
			_, _ = w.Write([]byte(`{"ok":false,"description":"unavailable"}`))
			return
		}
		var body struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		*sent = append(*sent, body.Text)
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	t.Cleanup(server.Close)
	return NewCronManager(db, "test", botapi.NewWithBaseURL("t", server.URL), account.NewService(db)), sent, down
}

func dueBill(name, creator string) map[string]any {
	now := datetime.Now()
	return map[string]any{
		"name": name, "amount": 100_000, "reminderEnabled": true, "reminderType": ReminderTypeCustom,
		"reminderDate": now.Day(), "reminderTime": HourLabel(now), "createdByUserId": creator,
	}
}

func TestRoutineReminders_OnlyForAccountsStillInUse(t *testing.T) {
	link := map[string]any{"telegramId": 1, "active": true}
	cm, sent, _ := newTestManager(t, docs{
		"users/u1/telegram_link/main": link,
		"users/u2/telegram_link/main": link,

		"users/u1/accounts/a1":                    {"name": "Pribadi"},
		"users/u1/accounts/a1/routine_expenses/1": dueBill("private*", "u1"),

		"users/u1/accounts/a2":                    {"name": "Dibagikan", "sharedAccountId": "s1", "migrated": true},
		"users/u1/accounts/a2/routine_expenses/2": dueBill("salinan lama", "u1"),

		"users/u1/accounts/hapus/routine_expenses/3": dueBill("akun terhapus", "u1"),

		"sharedAccounts/s1":                    {"ownerUserId": "u1"},
		"sharedAccounts/s1/members/u3":         {"role": "MEMBER"},
		"sharedAccounts/s1/routine_expenses/4": dueBill("shared", "u1"),
		"sharedAccounts/s1/routine_expenses/5": dueBill("mantan anggota", "u2"),
	})

	cm.processRoutineExpenseReminders(context.Background())

	got := strings.Join(*sent, "\n")
	if len(*sent) != 2 || !strings.Contains(got, `private\*`) || !strings.Contains(got, "shared") {
		t.Errorf("sent = %q, want only the private and the shared bill", *sent)
	}
}

func TestReminders_FailedSendIsRetriedAndSentOnce(t *testing.T) {
	now := datetime.Now()
	cm, sent, down := newTestManager(t, docs{
		"users/u1/telegram_link/main":             {"telegramId": 1, "active": true, "reminderEnabled": true, "reminderTime": HourLabel(now)},
		"users/u1/accounts/a1":                    {"name": "Pribadi"},
		"users/u1/accounts/a1/routine_expenses/1": dueBill("listrik", "u1"),
	})

	*down = true
	cm.runHourly()
	if len(*sent) != 0 {
		t.Fatalf("sent = %q while Telegram was down", *sent)
	}

	*down = false
	cm.runHourly()
	cm.runHourly()
	if len(*sent) != 2 || !slices.Contains(*sent, DailyNoTransactionMessage) {
		t.Errorf("sent = %q, want the bill and the daily nudge once each", *sent)
	}
}
