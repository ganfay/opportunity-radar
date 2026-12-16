// Package telegram is a tiny Bot API client (getUpdates + sendMessage) and a
// parser for the student's replies to the digest ("#22 цікаво", "#7 пропуск: 3 курс").
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ganfay/opportunity-radar/internal/secrets"
)

// PollTimeout is how long one getUpdates call waits for a message (long polling).
const PollTimeout = 50 * time.Second

type Client struct {
	BaseURL string // https://api.telegram.org
	Token   secrets.Secret
	HTTP    *http.Client
}

func New(token secrets.Secret) *Client {
	return &Client{BaseURL: "https://api.telegram.org", Token: token, HTTP: &http.Client{Timeout: PollTimeout + 30*time.Second}}
}

// call POSTs JSON. The token is part of the URL, so errors never include the URL.
func (c *Client) call(ctx context.Context, method string, params, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.post(ctx, method, "application/json", body, out)
}

// SendPhoto sends a PNG with an HTML caption (max 1024 chars).
func (c *Client) SendPhoto(ctx context.Context, chatID int64, png []byte, caption string, silent bool) error {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	_ = w.WriteField("caption", caption)
	_ = w.WriteField("parse_mode", "HTML")
	_ = w.WriteField("disable_notification", strconv.FormatBool(silent))
	part, err := w.CreateFormFile("photo", "radar.png")
	if err != nil {
		return err
	}
	if _, err := part.Write(png); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.post(ctx, "sendPhoto", w.FormDataContentType(), buf.Bytes(), nil)
}

func (c *Client) post(ctx context.Context, method, contentType string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/bot"+c.Token.Value()+"/"+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("telegram %s: build request failed", method)
	}
	req.Header.Set("Content-Type", contentType)
	res, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("telegram %s: network error", method)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 10<<20))
	if err != nil {
		return fmt.Errorf("telegram %s: read body failed", method)
	}
	var r struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("telegram %s: HTTP %d, not JSON", method, res.StatusCode)
	}
	if !r.OK {
		return fmt.Errorf("telegram %s: %s", method, r.Description)
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

type Message struct {
	MessageID int64 `json:"message_id"`
	Chat      struct {
		ID int64 `json:"id"`
	} `json:"chat"`
	From *struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Text string `json:"text"`
}

type Update struct {
	UpdateID int64          `json:"update_id"`
	Message  *Message       `json:"message"`
	Callback *CallbackQuery `json:"callback_query"`
}

// Updates returns new messages. Telegram keeps them for 24 hours only.
// wait > 0 = long polling: Telegram holds the request until a message comes or wait passes.
func (c *Client) Updates(ctx context.Context, offset int64, wait time.Duration) ([]Update, error) {
	var ups []Update
	err := c.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": int(wait.Seconds()), "allowed_updates": []string{"message", "callback_query"}}, &ups)
	return ups, err
}

// Send sends HTML text (split into 4000-char parts), as a reply when replyTo != 0.
// silent = no notification sound (confirmations); the daily digest is sent loud by send_tg.py.
func (c *Client) Send(ctx context.Context, chatID int64, html string, replyTo int64, silent bool) error {
	for i, part := range chunks(html, MaxText) {
		p := map[string]any{"chat_id": chatID, "text": part, "parse_mode": "HTML",
			"link_preview_options": map[string]any{"is_disabled": true}, "disable_notification": silent}
		if replyTo != 0 && i == 0 {
			p["reply_parameters"] = map[string]any{"message_id": replyTo, "allow_sending_without_reply": true}
		}
		if err := c.call(ctx, "sendMessage", p, nil); err != nil {
			return err
		}
	}
	return nil
}

// MaxText is the longest text (with tags) sent as one message; Telegram's limit is 4096.
const MaxText = 4000

const foldOpen, foldClose = "<blockquote expandable>", "</blockquote>"

// chunks splits at line breaks. A fold that is open at the cut is closed and opened again
// in the next part: Telegram rejects a message with an unclosed tag. The added tags
// (about 40 characters) fit between MaxText and Telegram's limit.
func chunks(s string, max int) []string {
	var out []string
	for utf8.RuneCountInString(s) > max {
		r := []rune(s)
		cut := max
		for i := max; i > max/2; i-- { // prefer a line break
			if r[i] == '\n' {
				cut = i
				break
			}
		}
		out = append(out, string(r[:cut]))
		s = string(r[cut:])
	}
	out = append(out, s)
	open := false
	for i, part := range out {
		if open {
			part = foldOpen + strings.TrimPrefix(part, "\n")
		}
		open = strings.LastIndex(part, foldOpen) > strings.LastIndex(part, foldClose)
		if open {
			part += foldClose
		}
		out[i] = part
	}
	return out
}
