package transaction

import (
	"context"
	"testing"
	"time"

	"github.com/mthidayat/dompet-cerdas-go/internal/domain"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/datetime"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/gemini"
)

func fixNow(t *testing.T, date string) {
	t.Helper()
	fixed, err := time.ParseInLocation(time.DateOnly, date, datetime.Location())
	if err != nil {
		t.Fatal(err)
	}
	previous := nowFunc
	nowFunc = func() time.Time { return fixed.Add(10 * time.Hour) }
	t.Cleanup(func() { nowFunc = previous })
}

type wantItem struct {
	amount      int64
	description string
	hint        string
	date        string
}

// TestParse_MoneyIsNeverSilentlyWrong covers messages the bot used to record with
// a wrong nominal, direction or date. autoSave=false means the user must confirm.
func TestParse_MoneyIsNeverSilentlyWrong(t *testing.T) {
	fixNow(t, "2026-12-23")

	tests := []struct {
		message  string
		items    []wantItem // nil: not a transaction for the local parser
		autoSave bool
	}{
		// Pesan jelas tetap tersimpan otomatis.
		{"kopi 25rb", []wantItem{{25_000, "kopi", "Food", ""}}, true},
		{"makan 20.000", []wantItem{{20_000, "makan", "Food", ""}}, true},
		{"iuran Rp 500", []wantItem{{500, "iuran", "", ""}}, true},
		{"gaji 5jt", []wantItem{{5_000_000, "gaji", "Income", ""}}, true},
		{"beli jam 500000", []wantItem{{500_000, "beli jam", "", ""}}, true},
		{"beli 2 kopi 30rb", []wantItem{{30_000, "beli 2 kopi", "Food", ""}}, true},
		{"makan jam 12 25rb", []wantItem{{25_000, "makan jam 12", "Food", ""}}, true},
		{"makan jam 12.30 25rb", []wantItem{{25_000, "makan jam 12.30", "Food", ""}}, true},

		// Nominal.
		{"kopi 15 rebu", []wantItem{{15_000, "kopi", "Food", ""}}, true},
		{"sewa Rp 50.000,00", []wantItem{{50_000, "sewa", "", ""}}, true},
		{"sewa 50,000.00", []wantItem{{50_000, "sewa", "", ""}}, true},
		{"beli ayam 1,5kg 60rb", []wantItem{{60_000, "beli ayam 1,5kg", "Food", ""}}, true},
		{"bayar 1,5jt kos, parkir 5rb", []wantItem{{1_500_000, "bayar   kos", "", ""}, {5_000, "parkir", "Transportation", ""}}, false},
		{"kopi 2x15rb", []wantItem{{30_000, "kopi 2x", "Food", ""}}, false},
		{"kopi 15rb x 2", []wantItem{{30_000, "kopi   x 2", "Food", ""}}, false},
		{"telur 3 pcs @2rb", []wantItem{{6_000, "telur 3 pcs @", "", ""}}, false},
		{"permen 500", []wantItem{{500, "permen", "", ""}}, false},
		{"beli mobil 150jt", []wantItem{{150_000_000, "beli mobil", "", ""}}, false},
		{"kabel 5m", []wantItem{{5_000_000_000, "kabel", "", ""}}, false},
		{"servis 1.500rb", []wantItem{{1_500, "servis", "", ""}}, false},
		{"jajan 5000,3000", []wantItem{{50_003_000, "jajan", "", ""}}, false},
		{"kopi 15 roti 20rb", []wantItem{{20_000, "kopi 15 roti", "Food", ""}}, false},
		{"makan jam 12", nil, false},
		{"makan jam 12:30", nil, false},
		{"top 5", nil, false},
		{"transfer ke 1234567890", nil, false},
		{"pulsa 081234567890", nil, false},

		// Koreksi bukan transaksi baru.
		{"hapus 25rb kopi", nil, false},
		{"batalkan kopi 25rb", nil, false},
		{"ganti kopi tadi jadi 30rb", nil, false},
		{"ganti oli 150rb", []wantItem{{150_000, "ganti oli", "", ""}}, true},

		// Arah uang.
		{"coffee 20rb", []wantItem{{20_000, "coffee", "Food", ""}}, true},
		{"bayar gaji pembantu 2jt", []wantItem{{2_000_000, "bayar gaji pembantu", "", ""}}, true},
		{"gaji supir 2jt", []wantItem{{2_000_000, "gaji supir", "", ""}}, true},
		{"terima utang dari budi 500rb", []wantItem{{500_000, "terima utang dari budi", "Income", ""}}, true},
		{"bayar utang 500rb", []wantItem{{500_000, "bayar utang", "Bill", ""}}, true},
		{"botol 5rb", []wantItem{{5_000, "botol", "", ""}}, true},

		// Tanggal.
		{"makan kemarin 25rb", []wantItem{{25_000, "makan", "Food", "2026-12-22"}}, false},
		{"bensin 2 hari lalu 50rb", []wantItem{{50_000, "bensin", "Transportation", "2026-12-21"}}, false},
		{"makan kemarin lusa 25rb", []wantItem{{25_000, "makan", "Food", "2026-12-21"}}, false},
		{"bensin tgl 20 50rb", []wantItem{{50_000, "bensin", "Transportation", "2026-12-20"}}, false},
		{"bensin tgl 25 50rb", []wantItem{{50_000, "bensin", "Transportation", "2026-11-25"}}, false},
		{"kado 28 desember 50rb", []wantItem{{50_000, "kado", "", "2025-12-28"}}, false},
		{"kado tgl 3/11 50rb", []wantItem{{50_000, "kado", "", "2026-11-03"}}, false},
		{"beli 1/2 kg ayam 30rb", []wantItem{{30_000, "beli 1/2 kg ayam", "Food", ""}}, true},
		{"makan minggu lalu 25rb", []wantItem{{25_000, "makan minggu lalu", "Food", ""}}, false},
		{"kemarin makan 25rb, parkir 5rb", []wantItem{{25_000, "makan", "Food", "2026-12-22"}, {5_000, "parkir", "Transportation", "2026-12-22"}}, false},
		{"1. kopi 18rb\n2. roti 5rb", []wantItem{{18_000, "kopi", "Food", ""}, {5_000, "roti", "Food", ""}}, false},
	}

	for _, tt := range tests {
		t.Run(tt.message, func(t *testing.T) {
			got, err := ParseWithFallback(context.Background(), tt.message, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil {
				if tt.items != nil {
					t.Fatalf("not parsed, want %+v", tt.items)
				}
				return
			}
			if len(got.Items) != len(tt.items) {
				t.Fatalf("items = %+v, want %+v", got.Items, tt.items)
			}
			for i, want := range tt.items {
				item := got.Items[i]
				if (wantItem{item.Amount, item.Description, item.CategoryHint, item.Date}) != want {
					t.Errorf("item %d = %+v, want %+v", i, item, want)
				}
			}
			if auto := ShouldAutoSave(got, false); auto != tt.autoSave {
				t.Errorf("ShouldAutoSave = %v, want %v", auto, tt.autoSave)
			}
		})
	}
}

func TestParseWithFallback_AIResultGetsDateFromMessage(t *testing.T) {
	fixNow(t, "2026-12-23")
	stub := &stubTextParser{result: &domain.HybridTransactionParseResult{
		Items: []domain.ParsedTransactionDraft{{Amount: 6_000, Description: "minum"}},
	}}
	got, err := ParseWithFallback(context.Background(), "kemarin minum enam ribu", stub)
	if err != nil || got == nil {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if got.Items[0].Date != "2026-12-22" {
		t.Errorf("Date = %q, want 2026-12-22", got.Items[0].Date)
	}
}

func TestParseWithFallback_CorrectionNeverReachesAI(t *testing.T) {
	stub := &stubTextParser{}
	got, err := ParseWithFallback(context.Background(), "hapus beli kopi lima ribu", stub)
	if got != nil || err != nil || stub.called {
		t.Errorf("got %+v, err %v, AI called %v", got, err, stub.called)
	}
}

func TestBuildManualPayload_UsesGivenDate(t *testing.T) {
	if got := BuildManualPayload(1, "c1", "x", "", "", nil, "2026-12-22")["date"]; got != "2026-12-22" {
		t.Errorf("date = %v, want 2026-12-22", got)
	}
	if got := BuildManualPayload(1, "c1", "x", "", "", nil, "")["date"]; got != datetime.TodayString() {
		t.Errorf("date = %v, want today", got)
	}
}

type incomeClassifier struct{}

func (incomeClassifier) ClassifyCategory(context.Context, string, []gemini.CategoryCandidate) (gemini.CategoryChoice, error) {
	return gemini.CategoryChoice{CategoryID: "gaji", CategoryName: "Gaji", Confidence: gemini.ConfidenceHigh}, nil
}

func TestResolveCategoryChoice_OutgoingIntoIncomeNeedsConfirmation(t *testing.T) {
	categories := []domain.Category{{ID: "gaji", Name: "Gaji", Type: "INCOME"}, {ID: "lain", Name: "Lainnya", Type: "EXPENSE"}}

	got, err := ResolveCategoryChoice(context.Background(), incomeClassifier{}, "bayar gaji pembantu", categories, "")
	if err != nil || got.Confidence != gemini.ConfidenceLow {
		t.Errorf("got %+v, err %v, want low confidence", got, err)
	}
	got, err = ResolveCategoryChoice(context.Background(), incomeClassifier{}, "uang masuk kantor", categories, "")
	if err != nil || got.Confidence != gemini.ConfidenceHigh {
		t.Errorf("got %+v, err %v, want high confidence", got, err)
	}
}
