package telegram

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"cloud.google.com/go/firestore"

	"github.com/mthidayat/dompet-cerdas-go/internal/domain"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/firestoretest"
)

func press(data string) map[string]any {
	return map[string]any{"callback_query": map[string]any{
		"id":      "cb",
		"data":    data,
		"message": map[string]any{"message_id": float64(7), "chat": map[string]any{"id": float64(42)}},
	}}
}

func newDraft(t *testing.T, h *Handler, db *firestore.Client, names ...string) string {
	t.Helper()
	firestoretest.Seed(t, db, docs{
		"users/u1/accounts/a1":               {"name": "Pribadi"},
		"users/u1/accounts/a1/categories/c1": {"name": "Makanan", "type": "EXPENSE"},
		"users/u1/telegram_link/main":        {"telegramId": 42, "active": true, "defaultAccountId": "a1"},
	})
	session := domain.TextTransactionSession{UserID: "u1", TelegramID: 42, AccountID: "a1", AccountName: "Pribadi"}
	for _, name := range names {
		session.Items = append(session.Items, domain.TextTransactionSessionItem{
			Amount: 10_000, Description: name, CategoryID: "c1", CategoryName: "Makanan",
		})
	}
	id, err := h.sessions.Create(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func savedDescriptions(t *testing.T, db *firestore.Client) []string {
	t.Helper()
	snaps, err := db.Collection("users/u1/accounts/a1/transactions").Documents(context.Background()).GetAll()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, snap := range snaps {
		names = append(names, snap.Data()["description"].(string))
	}
	slices.Sort(names)
	return names
}

func TestDraft_SecondSavePressKeepsTheSuccessMessage(t *testing.T) {
	h, db, telegram := newTestHandler(t, nil)
	id := newDraft(t, h, db, "kopi")

	for range 2 {
		if err := h.ProcessBotUpdate(context.Background(), press("mtc_"+id)); err != nil {
			t.Fatal(err)
		}
	}
	if got := savedDescriptions(t, db); len(got) != 1 {
		t.Errorf("saved = %v, want one", got)
	}

	var edits []string
	notice := ""
	for _, call := range telegram.calls {
		if call.method == "editMessageText" {
			edits = append(edits, call.body["text"].(string))
		}
		if call.method == "answerCallbackQuery" {
			notice, _ = call.body["text"].(string)
		}
	}
	if len(edits) != 1 || !strings.Contains(edits[0], "berhasil") {
		t.Errorf("edits = %q, want only the success message", edits)
	}
	if notice == "" {
		t.Error("the second press must still get a notice")
	}
}

func TestDraft_SecondRemovePressDoesNotDeleteAnotherItem(t *testing.T) {
	h, db, _ := newTestHandler(t, nil)
	id := newDraft(t, h, db, "kopi", "parkir", "bensin")

	// Two presses on the same button, both from the three-item keyboard.
	for range 2 {
		if err := h.ProcessBotUpdate(context.Background(), press("mtr_"+id+"_0_3")); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.ProcessBotUpdate(context.Background(), press("mtc_"+id)); err != nil {
		t.Fatal(err)
	}
	if got := savedDescriptions(t, db); !slices.Equal(got, []string{"bensin", "parkir"}) {
		t.Errorf("saved = %v, want bensin and parkir", got)
	}
}

func TestDraft_SaveCanBeRetriedAfterAReadFailure(t *testing.T) {
	faults := &firestoretest.Faults{}
	h, db, _ := newTestHandler(t, faults)
	id := newDraft(t, h, db, "kopi")

	faults.Read = func(paths []string) error {
		if slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, "users/u1/accounts") }) {
			return firestoretest.Unavailable
		}
		return nil
	}
	_ = h.ProcessBotUpdate(context.Background(), press("mtc_"+id))
	faults.Read = nil
	if got := savedDescriptions(t, db); len(got) != 0 {
		t.Fatalf("saved = %v during the outage", got)
	}

	if err := h.ProcessBotUpdate(context.Background(), press("mtc_"+id)); err != nil {
		t.Fatal(err)
	}
	if got := savedDescriptions(t, db); len(got) != 1 {
		t.Errorf("saved = %v, want the retry to work", got)
	}
}

type fakeAI struct {
	transcript string
	parsed     int
}

func (f *fakeAI) TranscribeAudio(context.Context, []byte, string) (string, error) {
	return f.transcript, nil
}

func (f *fakeAI) ParseTransaction(_ context.Context, message string) (*domain.HybridTransactionParseResult, error) {
	f.parsed++
	if !strings.Contains(message, "lima belas ribu") {
		return nil, errors.New("not a transaction")
	}
	return &domain.HybridTransactionParseResult{Items: []domain.ParsedTransactionDraft{{Amount: 15_000, Description: "kopi"}}}, nil
}

func TestVoice_SpelledOutAmountUsesTheAIParser(t *testing.T) {
	h, db, telegram := newTestHandler(t, nil)
	newDraft(t, h, db, "x")
	ai := &fakeAI{transcript: "kopi lima belas ribu"}
	h.transcriber, h.transactionParser = ai, ai

	err := h.ProcessBotUpdate(context.Background(), map[string]any{"message": map[string]any{
		"from": map[string]any{"id": float64(42)}, "voice": map[string]any{"file_id": "f"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(telegram.texts(), "\n"); !strings.Contains(got, "Rp 15.000") {
		t.Errorf("reply = %q", got)
	}
}

// Questions must be answered from the data and never reach the AI parser.
func TestQuestions_AnsweredWithoutAI(t *testing.T) {
	h, db, telegram := newTestHandler(t, nil)
	newDraft(t, h, db, "x")
	firestoretest.Seed(t, db, docs{
		"users/u1/accounts/a1/categories/c2":   {"name": "Gaji", "type": "INCOME"},
		"users/u1/accounts/a1/transactions/t1": {"amount": 100_000, "date": "2024-03-05", "categoryId": "c2"},
		"users/u1/accounts/a1/transactions/t2": {"amount": 30_000, "date": "2024-03-06", "categoryId": "dihapus"},
	})
	ai := &fakeAI{}
	h.transactionParser = ai

	for message, want := range map[string]string{
		"cek saldo":                   "Rp 70.000",
		"berapa saldo saya":           "Rp 70.000",
		"saldo?":                      "Rp 70.000",
		"pengeluaran maret 2024":      "Pengeluaran Maret 2024*: Rp 30.000",
		"pemasukan bulan maret 2024?": "Pemasukan Maret 2024*: Rp 100.000",
	} {
		telegram.calls = nil
		if err := h.ProcessBotUpdate(context.Background(), textUpdate(1, 42, message)); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(telegram.texts(), "\n"); !strings.Contains(got, want) {
			t.Errorf("%q: reply = %q, want %q", message, got, want)
		}
	}
	if ai.parsed != 0 {
		t.Errorf("AI parser called %d times", ai.parsed)
	}
}

func TestShortenDescription_KeepsValidUTF8(t *testing.T) {
	got := shortenDescription(strings.Repeat("é", 200))
	if !utf8.ValidString(got) {
		t.Errorf("invalid UTF-8: %q", got)
	}
}
