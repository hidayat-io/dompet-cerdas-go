package antigravity

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func clientAnswering(t *testing.T, body string) *Client {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	t.Cleanup(server.Close)
	client, err := NewClient(server.URL, "key", "")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestGenerateInsights_IncompleteAnswerIsAnError(t *testing.T) {
	for name, body := range map[string]string{
		"empty":   `{"choices":[{"message":{"content":"  "},"finish_reason":"stop"}]}`,
		"cut off": `{"choices":[{"message":{"content":"Pengeluaran kamu"},"finish_reason":"length"}]}`,
	} {
		if text, _, err := clientAnswering(t, body).GenerateInsights(context.Background(), "p", ""); err == nil {
			t.Errorf("%s: got %q, want an error", name, text)
		}
	}
}

func TestParseTransaction_AmountsAsWrittenByModels(t *testing.T) {
	for amount, want := range map[string]int64{
		`25000`: 25_000, `25000.0`: 25_000, `25000.00`: 25_000, `25.000`: 25_000, `"25.000"`: 25_000, `"Rp 25rb"`: 25_000, `2.5e4`: 25_000,
	} {
		body := `{"choices":[{"message":{"content":"{\"items\":[{\"amount\":` + escape(amount) + `,\"description\":\"kopi\"}]}"}}]}`
		got, err := clientAnswering(t, body).ParseTransaction(context.Background(), "kopi")
		if err != nil {
			t.Errorf("amount %s: %v", amount, err)
			continue
		}
		if got.Items[0].Amount != want {
			t.Errorf("amount %s = %d, want %d", amount, got.Items[0].Amount, want)
		}
	}
}

func escape(s string) string {
	out := ""
	for _, r := range s {
		if r == '"' {
			out += `\`
		}
		out += string(r)
	}
	return out
}
