package botapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
)

// Client is a minimal Telegram Bot API HTTP client.
type Client struct {
	token      string
	httpClient *http.Client
	baseURL    string
}

// New creates a bot client.
func New(token string) *Client {
	return &Client{
		token: token,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		baseURL: "https://api.telegram.org",
	}
}

// NewWithBaseURL creates a client for another server, used by tests.
func NewWithBaseURL(token, baseURL string) *Client {
	c := New(token)
	c.baseURL = baseURL
	return c
}

// do sends a request. The bot token is part of every URL and http.Client puts
// the URL in its errors, so only the underlying cause is passed on.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	resp, err := c.httpClient.Do(req)
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return nil, fmt.Errorf("telegram request failed: %w", urlErr.Err)
	}
	return resp, err
}

// SendMessage sends a text message, split up when it is over Telegram's limit.
// parseMode may be "Markdown" or empty.
func (c *Client) SendMessage(ctx context.Context, chatID int64, text, parseMode string) error {
	_, err := c.SendMessageWithKeyboard(ctx, chatID, text, parseMode, nil)
	return err
}

// AnswerCallbackQuery answers an inline keyboard callback.
func (c *Client) AnswerCallbackQuery(ctx context.Context, callbackQueryID, text string) error {
	payload := map[string]interface{}{
		"callback_query_id": callbackQueryID,
	}
	if text != "" {
		payload["text"] = text
	}
	return c.post(ctx, "answerCallbackQuery", payload, nil)
}

// EditMessageText edits an existing message.
func (c *Client) EditMessageText(ctx context.Context, chatID int64, messageID int, text, parseMode string, replyMarkup interface{}) error {
	payload := map[string]interface{}{
		"chat_id":    chatID,
		"message_id": messageID,
		"text":       text,
	}
	if parseMode != "" {
		payload["parse_mode"] = parseMode
	}
	if replyMarkup != nil {
		payload["reply_markup"] = replyMarkup
	}
	err := c.postText(ctx, "editMessageText", payload, nil)
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil
	}
	return err
}

// DeleteMessage removes a message; the bot uses it for its temporary progress
// notices.
func (c *Client) DeleteMessage(ctx context.Context, chatID int64, messageID int) error {
	payload := map[string]interface{}{
		"chat_id":    chatID,
		"message_id": messageID,
	}
	return c.post(ctx, "deleteMessage", payload, nil)
}

// GetFilePath resolves a Telegram file_id to a downloadable path.
func (c *Client) GetFilePath(ctx context.Context, fileID string) (string, error) {
	var result struct {
		FilePath string `json:"file_path"`
	}
	if err := c.post(ctx, "getFile", map[string]interface{}{"file_id": fileID}, &result); err != nil {
		return "", err
	}
	return result.FilePath, nil
}

// DownloadFile downloads a file from Telegram servers.
func (c *Client) DownloadFile(ctx context.Context, filePath string) ([]byte, error) {
	endpoint := fmt.Sprintf("%s/file/bot%s/%s", c.baseURL, c.token, filePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("telegram download %d: %s", resp.StatusCode, string(body))
	}
	return io.ReadAll(resp.Body)
}

// SendMessageWithKeyboard sends a message with an inline keyboard. A long message
// is split up and the last part carries the keyboard; its id is returned.
func (c *Client) SendMessageWithKeyboard(ctx context.Context, chatID int64, text, parseMode string, keyboard interface{}) (int, error) {
	if c == nil || c.token == "" {
		return 0, errors.New("telegram bot token not configured")
	}

	var result struct {
		MessageID int `json:"message_id"`
	}
	parts := splitMessage(text)
	for i, part := range parts {
		payload := map[string]interface{}{
			"chat_id": chatID,
			"text":    part,
		}
		if parseMode != "" {
			payload["parse_mode"] = parseMode
		}
		if keyboard != nil && i == len(parts)-1 {
			payload["reply_markup"] = keyboard
		}
		if err := c.postText(ctx, "sendMessage", payload, &result); err != nil {
			return 0, err
		}
	}
	return result.MessageID, nil
}

// maxMessageLength is just under Telegram's limit of 4096 UTF-16 units.
const maxMessageLength = 4000

// splitMessage cuts at line ends, because Markdown entities never span lines in
// our messages. Only a single line over the limit is cut in the middle.
func splitMessage(text string) []string {
	length := func(s string) int { return len(utf16.Encode([]rune(s))) }

	var parts []string
	current := ""
	for _, line := range strings.SplitAfter(text, "\n") {
		if current != "" && length(current)+length(line) > maxMessageLength {
			parts = append(parts, current)
			current = ""
		}
		for length(line) > maxMessageLength {
			runes := []rune(line)
			// A rune is at most two units, so half the limit always fits.
			parts = append(parts, string(runes[:maxMessageLength/2]))
			line = string(runes[maxMessageLength/2:])
		}
		current += line
	}
	if strings.TrimSpace(current) != "" || len(parts) == 0 {
		parts = append(parts, current)
	}
	return parts
}

var markdownEscape = regexp.MustCompile("\\\\([_*\\[`\\\\])")

// postText posts a message and, when Telegram cannot parse its Markdown (AI
// answers are not always valid), sends it once more as plain text.
func (c *Client) postText(ctx context.Context, method string, payload map[string]interface{}, out interface{}) error {
	err := c.post(ctx, method, payload, out)
	if err == nil || payload["parse_mode"] == nil || !strings.Contains(err.Error(), "can't parse entities") {
		return err
	}
	delete(payload, "parse_mode")
	text, _ := payload["text"].(string)
	payload["text"] = markdownEscape.ReplaceAllString(text, "$1")
	return c.post(ctx, method, payload, out)
}

func (c *Client) post(ctx context.Context, method string, payload map[string]interface{}, out interface{}) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/bot%s/%s", c.baseURL, c.token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}

	var envelope struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("telegram %s: decode: %w", method, err)
	}
	if !envelope.OK {
		return fmt.Errorf("telegram %s: %s", method, envelope.Description)
	}
	if out != nil && len(envelope.Result) > 0 {
		return json.Unmarshal(envelope.Result, out)
	}
	return nil
}
