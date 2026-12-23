package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"

	"github.com/mthidayat/dompet-cerdas-go/internal/modules/account"
	"github.com/mthidayat/dompet-cerdas-go/internal/modules/telegram/botapi"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/firestoretest"
)

type docs = map[string]map[string]any

// fakeTelegram records what the bot sends.
type fakeTelegram struct {
	mu    sync.Mutex
	calls []sentCall
	// respond may override the reply for a call; nil means success.
	respond func(call sentCall) (status int, body string)
}

type sentCall struct {
	method string
	body   map[string]any
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := sentCall{method: r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]}
	_ = json.NewDecoder(r.Body).Decode(&call.body)
	f.mu.Lock()
	f.calls = append(f.calls, call)
	respond := f.respond
	f.mu.Unlock()
	if respond != nil {
		if status, body := respond(call); body != "" {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
	}
	_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7}}`))
}

// texts returns the text of every message sent or edited, except progress notices.
func (f *fakeTelegram) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, call := range f.calls {
		if text, _ := call.body["text"].(string); text != "" && !strings.HasPrefix(text, "⏳") {
			out = append(out, text)
		}
	}
	return out
}

func newTestHandler(t *testing.T, faults *firestoretest.Faults) (*Handler, *firestore.Client, *fakeTelegram) {
	t.Helper()
	db := firestoretest.New(t, faults)
	telegram := &fakeTelegram{}
	server := httptest.NewServer(telegram)
	t.Cleanup(server.Close)

	accounts := account.NewService(db)
	h := NewHandler(db, accounts, account.NewRepository(db, accounts), nil, nil, nil, nil, nil, nil, "123:TOKEN", "", "https://app.example/")
	h.bot = botapi.NewWithBaseURL("123:TOKEN", server.URL)
	h.linkService.bot = h.bot
	return h, db, telegram
}

func textUpdate(id int, telegramID int64, text string) map[string]any {
	return map[string]any{
		"update_id": float64(id),
		"message": map[string]any{
			"from": map[string]any{"id": float64(telegramID), "first_name": "Budi"},
			"text": text,
		},
	}
}

func post(h *Handler, body string) int {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(body))
	h.HandleWebhook(c)
	return rec.Code
}

func docData(t *testing.T, db *firestore.Client, path string) map[string]any {
	t.Helper()
	snap, err := db.Doc(path).Get(context.Background())
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return snap.Data()
}

func TestStart_SendsLinkThatConnectsTheAccount(t *testing.T) {
	h, db, telegram := newTestHandler(t, nil)
	firestoretest.Seed(t, db, docs{
		"users/u1":                    {"activeAccountId": "a1"},
		"users/u1/accounts/a1":        {"name": "Keluarga"},
		"users/u1/telegram_link/main": {"telegramId": 42, "active": false, "reminderEnabled": true, "reminderTime": "19:00"},
		"users/u2/telegram_link/main": {"telegramId": 42, "active": true},
		"users/u3/telegram_link/main": {"telegramId": 43, "active": true},
	})
	ctx := context.Background()

	if err := h.ProcessBotUpdate(ctx, textUpdate(1, 42, "/start")); err != nil {
		t.Fatal(err)
	}
	_, token, ok := strings.Cut(telegram.texts()[0], "https://app.example/link-telegram?token=")
	if !ok {
		t.Fatalf("no link in %q", telegram.texts()[0])
	}

	result, err := h.linkService.LinkAccount(ctx, "u1", token)
	if err != nil {
		t.Fatal(err)
	}
	if result["accountName"] != "Keluarga" {
		t.Errorf("accountName = %v", result["accountName"])
	}

	link := docData(t, db, "users/u1/telegram_link/main")
	if link["active"] != true || link["reminderEnabled"] != true || link["reminderTime"] != "19:00" {
		t.Errorf("reminder settings must survive relinking: %v", link)
	}
	if got := docData(t, db, "users/u2/telegram_link/main")["active"]; got != false {
		t.Error("the previous owner's link must be deactivated")
	}
	if got := docData(t, db, "users/u3/telegram_link/main")["active"]; got != true {
		t.Error("someone else's link must stay active")
	}
	if userID, _, err := h.linkService.GetTelegramLinkContext(ctx, 42); err != nil || userID != "u1" {
		t.Errorf("telegram 42 resolves to %q (err %v), want u1", userID, err)
	}

	if _, err := h.linkService.LinkAccount(ctx, "u3", token); !errors.Is(err, ErrTokenUsed) {
		t.Errorf("reused token: err = %v, want ErrTokenUsed", err)
	}
}

func TestNotifyLinkSuccess_OnlyOwnTelegram(t *testing.T) {
	h, db, telegram := newTestHandler(t, nil)
	firestoretest.Seed(t, db, docs{"users/u1/telegram_link/main": {"telegramId": 42, "active": true}})

	for user, id := range map[string]int64{"u1": 99, "tanpa-link": 42} {
		if err := h.linkService.NotifyLinkSuccess(context.Background(), user, id, "X"); !errors.Is(err, ErrNotLinkedToCaller) {
			t.Errorf("%s -> %d: err = %v, want ErrNotLinkedToCaller", user, id, err)
		}
	}
	if sent := telegram.texts(); len(sent) != 0 {
		t.Fatalf("messages sent to strangers: %v", sent)
	}
	if err := h.linkService.NotifyLinkSuccess(context.Background(), "u1", 42, "X"); err != nil {
		t.Errorf("own telegram: %v", err)
	}
}

func TestWebhook_UnclaimedUpdateIsRetried(t *testing.T) {
	faults := &firestoretest.Faults{Commit: func([]string) error { return firestoretest.Unavailable }}
	h, _, telegram := newTestHandler(t, faults)

	if code := post(h, `{"update_id":1,"message":{"from":{"id":42},"text":"/help"}}`); code < 500 {
		t.Errorf("status = %d, want 5xx so Telegram sends it again", code)
	}
	faults.Commit = nil
	for range 2 {
		if code := post(h, `{"update_id":1,"message":{"from":{"id":42},"text":"/help"}}`); code != http.StatusOK {
			t.Errorf("status = %d, want 200", code)
		}
	}
	if err := h.WaitForUpdates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := len(telegram.texts()); got != 1 {
		t.Errorf("replies = %d, want exactly 1", got)
	}
}

func TestWebhook_ShutdownWaitsForRunningUpdate(t *testing.T) {
	h, db, telegram := newTestHandler(t, nil)
	release := make(chan struct{})
	telegram.respond = func(sentCall) (int, string) { <-release; return 0, "" }

	post(h, `{"update_id":5,"message":{"from":{"id":42},"text":"/help"}}`)

	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := h.WaitForUpdates(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want to still be waiting", err)
	}
	close(release)
	if err := h.WaitForUpdates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := docData(t, db, "telegram_processed_updates/5")["status"]; got != "processed" {
		t.Errorf("status = %v, want processed", got)
	}
}

func TestRunRecovered_PanicBecomesError(t *testing.T) {
	if err := runRecovered(func() error { panic("rusak") }); err == nil || !strings.Contains(err.Error(), "rusak") {
		t.Errorf("err = %v", err)
	}
}

// Without the owner's name on the link the header must still be right, and a
// stale name must not win over the real one.
func TestReply_UsesRealAccountName(t *testing.T) {
	h, db, telegram := newTestHandler(t, nil)
	firestoretest.Seed(t, db, docs{
		"users/u1/accounts/a2":        {"name": "Liburan"},
		"users/u1/telegram_link/main": {"telegramId": 42, "active": true, "defaultAccountId": "a2", "defaultAccountName": "Keluarga"},
	})
	if err := h.ProcessBotUpdate(context.Background(), textUpdate(1, 42, "saldo")); err != nil {
		t.Fatal(err)
	}
	if got := telegram.texts()[0]; !strings.Contains(got, "Akun: Liburan") {
		t.Errorf("reply = %q", got)
	}
}
