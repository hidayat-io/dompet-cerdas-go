package advisor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/firestore"

	"github.com/mthidayat/dompet-cerdas-go/internal/modules/account"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/datetime"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/firestoretest"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/gemini"
)

type docs = map[string]map[string]any

type fakeGenerator struct {
	calls int
	err   error
}

func (f *fakeGenerator) GenerateInsights(context.Context, string, string) (string, gemini.Usage, error) {
	f.calls++
	return "Analisis", gemini.Usage{TotalTokens: 1000}, f.err
}

func newTestService(t *testing.T, seed docs) (*Service, *fakeGenerator, *firestore.Client) {
	db := firestoretest.New(t, nil)
	firestoretest.Seed(t, db, docs{
		"users/u1/accounts/a1":               {"name": "Pribadi"},
		"users/u1/accounts/a1/categories/in": {"name": "Gaji", "type": "INCOME"},
		"users/u1/accounts/a1/categories/ex": {"name": "Makan", "type": "EXPENSE"},
	})
	firestoretest.Seed(t, db, seed)
	accounts := account.NewService(db)
	generator := &fakeGenerator{}
	return NewService(accounts, account.NewRepository(db, accounts), generator, NewQuotaManager(db)), generator, db
}

func TestAnalyze_TotalsCoverEveryTransactionOfTheMonth(t *testing.T) {
	seed := docs{
		// Smallest amount, so a top-150 cut would drop it; last year must not leak in.
		"users/u1/accounts/a1/transactions/gaji": {"amount": 5, "date": datetime.TodayString(), "categoryId": "in"},
		"users/u1/accounts/a1/transactions/lama": {"amount": 999, "date": "2020-05-05", "categoryId": "in"},
	}
	for i := range 160 {
		seed[fmt.Sprintf("users/u1/accounts/a1/transactions/t%d", i)] = map[string]any{"amount": 10, "date": datetime.TodayString(), "categoryId": "ex"}
	}
	service, _, _ := newTestService(t, seed)

	result, err := service.Analyze(context.Background(), "u1", "a1", ModeHealth)
	if err != nil {
		t.Fatal(err)
	}
	s := result.Summary
	if s.TotalTransactions != 161 || s.ExpenseTotal != 1600 || s.IncomeTotal != 5 || s.NetBalance != -1595 {
		t.Errorf("summary = %d transactions, expense %d, income %d, net %d", s.TotalTransactions, s.ExpenseTotal, s.IncomeTotal, s.NetBalance)
	}
}

func TestAnalyze_EmptyMonthDoesNotAskTheModel(t *testing.T) {
	service, generator, db := newTestService(t, nil)

	result, err := service.Analyze(context.Background(), "u1", "a1", ModeHealth)
	if err != nil || result.Markdown != NoDataReply {
		t.Errorf("result = %+v, err = %v", result, err)
	}
	if generator.calls != 0 {
		t.Error("the model was asked about an empty month")
	}
	if snap, _ := db.Doc("web_ai_limits/u1").Get(context.Background()); snap.Exists() {
		t.Error("quota was used for an empty month")
	}
}

func TestAnalyze_FailureGivesTheRequestBack(t *testing.T) {
	service, generator, _ := newTestService(t, docs{
		"users/u1/accounts/a1/transactions/t": {"amount": 10, "date": datetime.TodayString(), "categoryId": "ex"},
	})

	generator.err = errors.New("down")
	if _, err := service.Analyze(context.Background(), "u1", "a1", ModeSavings); err == nil {
		t.Fatal("want an error")
	}
	generator.err = nil
	if _, err := service.Analyze(context.Background(), "u1", "a1", ModeSavings); err != nil {
		t.Errorf("a failed analysis must not start the cooldown: %v", err)
	}

	_, err := service.Analyze(context.Background(), "u1", "a1", ModeSavings)
	if !errors.Is(err, ErrCooldown) || !strings.HasPrefix(err.Error(), "Mohon tunggu") {
		t.Errorf("err = %v, want an Indonesian cooldown message", err)
	}
}

func TestQuotaCommit_ConcurrentAnalysesBothCount(t *testing.T) {
	_, _, db := newTestService(t, docs{"web_ai_limits/u1": {"dailyTokensUsed": 100}})
	quota := NewQuotaManager(db)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := quota.Commit(context.Background(), "u1", 1000); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	snap, err := db.Doc("web_ai_limits/u1").Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Data()["dailyTokensUsed"]; got != int64(2100) {
		t.Errorf("dailyTokensUsed = %v, want 2100", got)
	}
}

func TestMonthlySummaries_NoMonthTwiceOnThe31st(t *testing.T) {
	service, _, _ := newTestService(t, nil)
	ac, err := service.accountService.GetAccountContext(context.Background(), "u1", "a1")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, datetime.Location())
	months, err := service.monthlySummaries(context.Background(), ac, now, 3)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"Desember 2026", "November 2026", "Oktober 2026"} {
		if months[i].Month != want {
			t.Errorf("month %d = %s, want %s", i, months[i].Month, want)
		}
	}
}

func TestIsOffTopic_LongAnalysisMentioningAIIsKept(t *testing.T) {
	if IsOffTopic("Sebagai AI advisor kamu, ini hasilnya. " + strings.Repeat("Pengeluaran makan naik 20%. ", 20)) {
		t.Error("a real analysis was rejected")
	}
	if !IsOffTopic("Maaf, sebagai AI saya tidak punya jawabannya.") {
		t.Error("a refusal was accepted")
	}
}
