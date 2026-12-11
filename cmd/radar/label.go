package main

import (
	"context"
	"fmt"
	"html"
	"strconv"
	"strings"

	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/store"
	"github.com/ganfay/opportunity-radar/internal/telegram"
)

// /label mode: one item at a time, 👍 / 👎 / 🤷, the message is edited in place to
// the next item. Answers go to the labels table (training data for ml/), they do
// not change card statuses. Callback data: "L:c:ID:v" card, "L:r:ID:v" raw post
// (v = 1, 0 or u = не знаю), "L:stop".

func isLabelCmd(m *telegram.Message) bool {
	t := strings.ToLower(strings.TrimSpace(m.Text))
	return t == "/label" || strings.HasPrefix(t, "/label ") || strings.HasPrefix(t, "/label@")
}

// labelScreen renders the next task, or the "all done" screen.
func labelScreen(ctx context.Context, svc *opps.Service, toast string) (string, [][]telegram.Button, error) {
	t, err := svc.NextToLabel(ctx)
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	if toast != "" {
		b.WriteString("<i>" + toast + "</i>\n")
	}
	if t.Card == nil && t.Raw == nil {
		c, err := svc.LabelCounts(ctx)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "✅ <b>Все розмічено.</b> Міток: %d (👍 %d · 👎 %d · 🤷 %d)\nНові картки — кнопками в дайджесті.",
			c.Items, c.Positive, c.Negative, c.Unsure)
		return b.String(), nil, nil
	}
	fmt.Fprintf(&b, "🏷 <b>Розмітка</b> · залишилось %d\n\n", t.Remaining)
	kind, id := "c", int64(0)
	if t.Card != nil {
		c := t.Card
		id = c.ID
		title := html.EscapeString(c.Title)
		if c.Link != "" {
			title = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(c.Link), title)
		}
		fmt.Fprintf(&b, "<b>#%d</b> %s\n", c.ID, title)
		meta := []string{c.Type}
		if c.Org != "" {
			meta = append(meta, clip(c.Org, 50))
		}
		if c.Deadline != "" {
			meta = append(meta, "до "+dayDate(c.Deadline))
		}
		b.WriteString("<i>" + html.EscapeString(strings.Join(meta, " · ")) + "</i>\n")
		if c.Summary != "" {
			b.WriteString("\n" + html.EscapeString(clip(c.Summary, 500)) + "\n")
		}
	} else {
		p := t.Raw
		kind, id = "r", p.ID
		fmt.Fprintf(&b, "🗑 <b>ШІ викинув цей пост</b>: <i>%s</i>\n", html.EscapeString(clip(p.AINote, 120)))
		where := p.Source
		if p.Where != "" {
			where += " · " + p.Where
		}
		b.WriteString("📍 " + html.EscapeString(where) + "\n")
		title := html.EscapeString(clip(p.Title, 120))
		if p.URL != "" {
			title = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(p.URL), title)
		}
		b.WriteString("<b>" + title + "</b>\n")
		if p.Body != "" {
			b.WriteString("\n" + html.EscapeString(clip(p.Body, 700)) + "\n")
		}
	}
	b.WriteString("\n<b>Хотів би, щоб радар тобі це показав?</b>")
	data := func(v string) string { return fmt.Sprintf("L:%s:%d:%s", kind, id, v) }
	kb := [][]telegram.Button{
		{{Text: "👍 Так", Data: data("1")}, {Text: "👎 Ні", Data: data("0")}, {Text: "🤷 Не знаю", Data: data("u")}},
		{{Text: "⏸ Пауза", Data: "L:stop"}},
	}
	return b.String(), kb, nil
}

// labelSend starts (or resumes) the mode with a new message.
func (b *bot) labelSend(ctx context.Context) error {
	text, kb, err := labelScreen(ctx, b.svc, "")
	if err != nil {
		return err
	}
	_, err = b.tg.SendKB(ctx, b.chatID, text, kb, true)
	return err
}

// labelTap handles an "L:..." button. Returns the toast.
func (b *bot) labelTap(ctx context.Context, msgID int64, data string) (string, error) {
	if data == "L:stop" {
		c, err := b.svc.LabelCounts(ctx)
		if err != nil {
			return "", err
		}
		text := fmt.Sprintf("⏸ <b>Пауза.</b> Міток: %d (👍 %d · 👎 %d · 🤷 %d). Продовжити: /label",
			c.Items, c.Positive, c.Negative, c.Unsure)
		return "⏸", b.tg.Edit(ctx, b.chatID, msgID, text, nil)
	}
	parts := strings.Split(data, ":")
	if len(parts) != 4 || (parts[1] != "c" && parts[1] != "r") {
		return "", fmt.Errorf("невідома кнопка")
	}
	id, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return "", fmt.Errorf("невідома кнопка")
	}
	var label *int
	toast := "🤷"
	switch parts[3] {
	case "1":
		one := 1
		label, toast = &one, "👍"
	case "0":
		zero := 0
		label, toast = &zero, "👎"
	case "u":
	default:
		return "", fmt.Errorf("невідома кнопка")
	}
	var oppID, rawID int64
	if parts[1] == "c" {
		oppID = id
	} else {
		rawID = id
	}
	if err := b.svc.SetLabel(ctx, oppID, rawID, label); err != nil {
		return "", err
	}
	prev := fmt.Sprintf("#%d", id)
	if parts[1] == "r" {
		prev = "пост"
	}
	text, kb, err := labelScreen(ctx, b.svc, prev+" → "+toast)
	if err != nil {
		return "", err
	}
	return toast, b.tg.Edit(ctx, b.chatID, msgID, text, kb)
}

// labelsCmd: radar labels [backfill].
func labelsCmd(ctx context.Context, st *store.Store, sub string) error {
	svc, err := newService(st)
	if err != nil {
		return err
	}
	switch sub {
	case "backfill":
		n, err := svc.BackfillLabels(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("backfill: %d cards labeled from history\n", n)
	case "":
	default:
		return usage()
	}
	c, err := svc.LabelCounts(ctx)
	if err != nil {
		return err
	}
	t, err := svc.NextToLabel(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("labels: %d items (1: %d, 0: %d, не знаю: %d; AI-skipped posts marked 1: %d), still to label in /label: %d\n",
		c.Items, c.Positive, c.Negative, c.Unsure, c.FromAIFilter, t.Remaining)
	return nil
}
