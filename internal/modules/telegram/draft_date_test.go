package telegram

import (
	"strings"
	"testing"

	"github.com/mthidayat/dompet-cerdas-go/internal/domain"
)

// The date named in the message must reach both the screen the user confirms and
// the document that is written.
func TestDraftDate_ShownAndSaved(t *testing.T) {
	items := []domain.TextTransactionSessionItem{
		{Amount: 25_000, Description: "makan", CategoryName: "Makanan", Date: "2026-12-22"},
		{Amount: 5_000, Description: "parkir", CategoryName: "Transport"},
	}

	inputs := manualInputs(items, nil)
	if inputs[0].Date != "2026-12-22" || inputs[1].Date != "" {
		t.Errorf("dates = %q, %q", inputs[0].Date, inputs[1].Date)
	}

	for name, body := range map[string]string{
		"preview": FormatTransactionDraftPreview(draftItems(items), false),
		"saved":   FormatTransactionBatchAdded(draftItems(items)),
	} {
		if strings.Count(body, "22 Des - Selasa") != 1 {
			t.Errorf("%s should show the date exactly once:\n%s", name, body)
		}
	}
}
