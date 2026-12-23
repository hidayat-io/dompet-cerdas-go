package telegram

import (
	"os"
	"testing"
	"time"

	"github.com/mthidayat/dompet-cerdas-go/internal/shared/datetime"
)

// Expected dates in these tests are written for 2026.
func TestMain(m *testing.M) {
	nowFunc = func() time.Time { return time.Date(2026, 8, 1, 12, 0, 0, 0, datetime.Location()) }
	os.Exit(m.Run())
}

// What a question resolves to, down to the dates that are queried.
func TestClassifyMessage(t *testing.T) {
	// Thursday.
	now := time.Date(2026, 1, 15, 10, 0, 0, 0, datetime.Location())

	tests := []struct {
		message    string
		intent     string
		start, end string // empty = whole history
	}{
		{"cek saldo", IntentQueryBalance, "", ""},
		{"berapa saldo saya", IntentQueryBalance, "", ""},
		{"saldo?", IntentQueryBalance, "", ""},
		{"lihat saldo", IntentQueryBalance, "", ""},
		{"lihat saldo?", IntentQueryBalance, "", ""},
		{"saldoku berapa?", IntentQueryBalance, "", ""},
		{"gimana saldo", IntentQueryBalance, "", ""},
		{"saldo bulan lalu", IntentQueryBalance, "2025-12-01", "2025-12-31"},

		{"tips hemat", IntentSavingsStrategy, "2026-01-01", "2026-01-31"},
		{"gimana keuanganku?", IntentFinancialAdvice, "2026-01-01", "2026-01-31"},
		{"apa yang bisa dikurangi", IntentExpenseAnalysis, "2026-01-01", "2026-01-31"},
		{"potong rambut", "", "", ""},
		{"transaksi potong rambut hari ini", IntentQueryDetails, "2026-01-15", "2026-01-15"},

		{"pengeluaran minggu lalu", IntentQueryExpenses, "2026-01-05", "2026-01-11"},
		{"pengeluaran minggu ini", IntentQueryExpenses, "2026-01-12", "2026-01-15"},
		{"pengeluaran bulan kemarin", IntentQueryExpenses, "2025-12-01", "2025-12-31"},
		{"pengeluaran kemarin", IntentQueryExpenses, "2026-01-14", "2026-01-14"},
		{"pengeluaran kemarin lusa", IntentQueryExpenses, "2026-01-13", "2026-01-13"},
		{"pengeluaran 3 hari lalu", IntentQueryExpenses, "2026-01-12", "2026-01-12"},
		{"pengeluaran tahun ini", IntentQueryExpenses, "2026-01-01", "2026-12-31"},
		{"pemasukan tahun lalu", IntentQueryIncome, "2025-01-01", "2025-12-31"},
		{"pemasukan 7 hari terakhir", IntentQueryIncome, "2026-01-09", "2026-01-15"},
		{"pengeluaran 30 hari terakhir", IntentQueryExpenses, "2025-12-17", "2026-01-15"},
		{"pengeluaran bulan januari", IntentQueryExpenses, "2026-01-01", "2026-01-31"},
		{"pengeluaran bulan desember", IntentQueryExpenses, "2025-12-01", "2025-12-31"},
		{"total pengeluaran maret 2024", IntentQueryExpenses, "2024-03-01", "2024-03-31"},
		{"pengeluaran tahun 2024", IntentQueryExpenses, "2024-01-01", "2024-12-31"},
		{"pengeluaran tanggal 5", IntentQueryExpenses, "2026-01-05", "2026-01-05"},
		{"kategori paling boros minggu lalu", IntentCategoryBreakdown, "2026-01-05", "2026-01-11"},
		{"transaksi 31 desember", IntentQueryDetails, "2025-12-31", "2025-12-31"},
		{"transaksi november 2025", IntentQueryDetails, "2025-11-01", "2025-11-30"},
	}

	for _, tt := range tests {
		got := classifyMessage(tt.message, now)
		if tt.intent == "" {
			if got != nil {
				t.Errorf("%q: intent = %s, want none", tt.message, got.Intent)
			}
			continue
		}
		if got == nil || got.Intent != tt.intent {
			t.Errorf("%q: got %+v, want intent %s", tt.message, got, tt.intent)
			continue
		}

		start, end := got.Parameters.SpecificDate, got.Parameters.SpecificDate
		if got.Parameters.TimeRange != "" {
			var err error
			if start, end, err = datetime.ResolveRange(got.Parameters.TimeRange, now); err != nil {
				t.Errorf("%q: %v", tt.message, err)
			}
		}
		if start != tt.start || end != tt.end {
			t.Errorf("%q: %s..%s, want %s..%s", tt.message, start, end, tt.start, tt.end)
		}
	}
}

// Every period needs a label a user can read, not the internal spec.
func TestFormatTimeRange_NewPeriods(t *testing.T) {
	for spec, want := range map[string]string{
		TimeRangePreviousWeek:  "minggu lalu",
		"custom_month:2025-12": "Desember 2025",
		"custom_year:2025":     "tahun 2025",
		"last_days:30":         "30 hari terakhir",
		"days_ago:3":           "3 hari lalu",
		"date:2025-12-31":      "tanggal 31 Des 2025 - Rabu",
	} {
		if got := FormatTimeRange(spec); got != want {
			t.Errorf("FormatTimeRange(%q) = %q, want %q", spec, got, want)
		}
	}
}
