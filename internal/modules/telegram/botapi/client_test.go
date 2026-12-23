package botapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf16"
)

// http.Client puts the full URL in its errors and the token is part of the URL,
// so an unwrapped error would leak the token into logs and Firestore.
func TestErrorsNeverContainToken(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close() // nothing listens here any more
	client := NewWithBaseURL("123:RAHASIA", server.URL)

	calls := map[string]func() error{
		"send": func() error { return client.SendMessage(context.Background(), 1, "x", "") },
		"download": func() error {
			_, err := client.DownloadFile(context.Background(), "photos/a.jpg")
			return err
		},
	}
	for name, call := range calls {
		err := call()
		if err == nil {
			t.Fatalf("%s: want an error", name)
		}
		if strings.Contains(err.Error(), "RAHASIA") {
			t.Errorf("%s: token leaked in %q", name, err)
		}
	}
}

func TestSendMessage_LongTextIsSplitWithoutLoss(t *testing.T) {
	var sent []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent = append(sent, body)
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer server.Close()

	for name, text := range map[string]string{
		"lines":    strings.Repeat("➖ kopi 😀 Rp 10.000\n", 600) + "akhir",
		"one line": strings.Repeat("😀", 5000),
	} {
		sent = nil
		keyboard := map[string]any{"inline_keyboard": []any{}}
		if _, err := NewWithBaseURL("t", server.URL).SendMessageWithKeyboard(context.Background(), 1, text, "Markdown", keyboard); err != nil {
			t.Fatal(err)
		}
		joined := ""
		for i, body := range sent {
			part := body["text"].(string)
			joined += part
			if n := len(utf16.Encode([]rune(part))); n > 4096 {
				t.Errorf("%s: part %d has %d units", name, i, n)
			}
			if _, has := body["reply_markup"]; has != (i == len(sent)-1) {
				t.Errorf("%s: part %d of %d has keyboard = %v", name, i, len(sent), has)
			}
		}
		if joined != text {
			t.Errorf("%s: text changed by splitting", name)
		}
	}
}

func TestSendMessage_InvalidMarkdownFallsBackToPlainText(t *testing.T) {
	var last map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = nil
		_ = json.NewDecoder(r.Body).Decode(&last)
		if last["parse_mode"] != nil {
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: can't parse entities: Can't find end of the entity"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer server.Close()

	if err := NewWithBaseURL("t", server.URL).SendMessage(context.Background(), 1, `*hemat di a\_b`, "Markdown"); err != nil {
		t.Fatal(err)
	}
	if last["text"] != "*hemat di a_b" {
		t.Errorf("text = %q", last["text"])
	}
}
