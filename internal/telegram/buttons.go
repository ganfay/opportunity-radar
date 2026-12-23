package telegram

import (
	"context"
	"strings"
)

// Button is an inline button under a message. Data comes back in a CallbackQuery
// (max 64 bytes).
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// CallbackQuery is a tap on an inline button.
type CallbackQuery struct {
	ID   string `json:"id"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

func markup(kb [][]Button) map[string]any {
	if kb == nil {
		kb = [][]Button{}
	}
	return map[string]any{"inline_keyboard": kb}
}

// SendKB sends one HTML message (max 4096 chars) with inline buttons and returns its id.
func (c *Client) SendKB(ctx context.Context, chatID int64, html string, kb [][]Button, silent bool) (int64, error) {
	// Over Telegram's 4096 limit: earlier parts go as plain messages (split at line
	// breaks, so tags opened on a line stay whole), the buttons go with the last one.
	parts := chunks(html, 4000)
	for _, part := range parts[:len(parts)-1] {
		if err := c.Send(ctx, chatID, part, 0, silent); err != nil {
			return 0, err
		}
	}
	html = parts[len(parts)-1]
	var m Message
	err := c.call(ctx, "sendMessage", map[string]any{"chat_id": chatID, "text": html, "parse_mode": "HTML",
		"link_preview_options": map[string]any{"is_disabled": true}, "disable_notification": silent,
		"reply_markup": markup(kb)}, &m)
	return m.MessageID, err
}

// Edit replaces the text and buttons of a sent message (a tap changes the card in place).
// The same text and buttons again (a double tap) is not an error.
func (c *Client) Edit(ctx context.Context, chatID, msgID int64, html string, kb [][]Button) error {
	err := c.call(ctx, "editMessageText", map[string]any{"chat_id": chatID, "message_id": msgID, "text": html,
		"parse_mode": "HTML", "link_preview_options": map[string]any{"is_disabled": true}, "reply_markup": markup(kb)}, nil)
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil
	}
	return err
}

// Delete removes a message of the bot (Telegram allows it for 48 hours).
func (c *Client) Delete(ctx context.Context, chatID, msgID int64) error {
	return c.call(ctx, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": msgID}, nil)
}

// MessageGone: the error says that this message was deleted or is too old to change.
// Other errors (network, too many requests) may pass.
func MessageGone(err error) bool {
	if err == nil {
		return false
	}
	for _, s := range []string{"message to edit not found", "message to delete not found", "message can't be edited", "message can't be deleted", "MESSAGE_ID_INVALID"} {
		if strings.Contains(err.Error(), s) {
			return true
		}
	}
	return false
}

// Command is a line of the bot's "/" menu.
type Command struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

func (c *Client) SetCommands(ctx context.Context, cmds []Command) error {
	return c.call(ctx, "setMyCommands", map[string]any{"commands": cmds}, nil)
}

// AnswerCallback stops the loading clock on the button; text (optional) is a short toast.
func (c *Client) AnswerCallback(ctx context.Context, id, text string) error {
	return c.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text}, nil)
}
