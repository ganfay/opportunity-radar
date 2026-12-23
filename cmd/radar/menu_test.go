package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ganfay/opportunity-radar/internal/secrets"
	"github.com/ganfay/opportunity-radar/internal/telegram"
)

type chatMsg struct {
	Text string
	KB   [][]telegram.Button
}

// chat is a fake Telegram: it keeps the bot's messages and checks them like the real one.
type chat struct {
	t      *testing.T
	b      *bot
	msgs   map[int64]chatMsg
	next   int64
	sent   int
	answer string // not empty: every edit fails with this
}

func newChat(t *testing.T, w world) *chat {
	c := &chat{t: t, msgs: map[int64]chatMsg{}, next: 100}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var p struct {
			ID     int64  `json:"message_id"`
			Text   string `json:"text"`
			Markup struct {
				KB [][]telegram.Button `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		fail := func(s string) { fmt.Fprintf(rw, `{"ok":false,"description":%q}`, "Bad Request: "+s) }
		_, known := c.msgs[p.ID]
		switch m := (chatMsg{p.Text, p.Markup.KB}); r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] {
		case "sendMessage":
			c.check(m)
			c.next++
			c.sent++
			p.ID = c.next
			c.msgs[p.ID] = m
		case "editMessageText":
			if c.answer != "" {
				fail(c.answer)
				return
			}
			if !known {
				fail("message to edit not found")
				return
			}
			c.check(m)
			if fmt.Sprint(m) == fmt.Sprint(c.msgs[p.ID]) {
				fail("message is not modified: same content")
				return
			}
			c.msgs[p.ID] = m
		case "deleteMessage":
			delete(c.msgs, p.ID)
		}
		fmt.Fprintf(rw, `{"ok":true,"result":{"message_id":%d}}`, p.ID)
	}))
	t.Cleanup(srv.Close)
	tg := telegram.New(secrets.Secret{})
	tg.BaseURL = srv.URL
	c.b = &bot{st: w.st, svc: w.svc, tg: tg, chatID: 1}
	return c
}

func (c *chat) check(m chatMsg) {
	c.t.Helper()
	if err := checkHTML(m.Text); err != nil {
		c.t.Errorf("%v\n%s", err, m.Text)
	}
	for _, row := range m.KB {
		if len(row) == 0 {
			c.t.Errorf("empty row under %q", m.Text)
		}
		for _, b := range row {
			if b.Text == "" || b.Data == "" || len(b.Data) > 64 {
				c.t.Errorf("bad button %+v", b)
			}
		}
	}
}

// press taps the first button that starts with label, in message id.
func (c *chat) press(id int64, label string) string {
	c.t.Helper()
	var seen []string
	for _, row := range c.msgs[id].KB {
		for _, b := range row {
			if strings.HasPrefix(b.Text, label) {
				toast, err := c.b.tap(context.Background(), id, b.Data)
				if err != nil {
					c.t.Fatalf("%s: %v", label, err)
				}
				return toast
			}
			seen = append(seen, b.Text)
		}
	}
	c.t.Fatalf("no button %q in %q", label, seen)
	return ""
}

func (c *chat) want(id int64, parts ...string) {
	c.t.Helper()
	all := c.msgs[id].Text
	for _, row := range c.msgs[id].KB {
		for _, b := range row {
			all += "\n[" + b.Text + "]"
		}
	}
	for _, p := range parts {
		no := strings.HasPrefix(p, "!")
		if strings.Contains(all, strings.TrimPrefix(p, "!")) == no {
			c.t.Errorf("want %q in:\n%s", p, all)
		}
	}
}

func TestMenuLivesInOneMessage(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	c := newChat(t, w)
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	const m = 101
	c.want(m, "[🆕 Нове · 2]", "[💙 Мої · 2]", "urgent")
	c.press(m, "🆕 Нове")
	c.want(m, "strong", "grant", "[👀 Слабший збіг · 3]", "[⬅️ Меню]", "!weak <b>")
	c.press(m, "🎟")
	c.want(m, "Нове · 1 з 2", "[Наступна ▶️]", "![◀️ Попередня]", "[⬅️ Нове]", "Подаєш?")
	c.press(m, "❌ Ні")
	c.want(m, "чому?", "[↩️ Скасувати]")
	c.press(m, "↩️ Скасувати")
	c.want(m, "Нове · 1 з 2", "Подаєш?")
	c.press(m, "✅ Так")
	c.want(m, "[📨 Подав]", "[Наступна ▶️]", "!Нове · ", "![◀️ Попередня]") // it left the list: the grant is next
	c.press(m, "Наступна")
	c.want(m, "grant", "Нове · 1 з 1", "![Наступна ▶️]")
	c.press(m, "❌ Ні")
	c.press(m, "нема часу")
	c.want(m, "нема часу", "![Наступна ▶️]", "[⬅️ Нове]")
	c.press(m, "⬅️ Нове")
	c.want(m, "Нових сильних карток нема", "[👀 Слабший збіг · 3]")
	c.press(m, "👀")
	c.press(m, "⬅️ Нове")
	c.press(m, "⬅️ Меню")
	c.press(m, "💙 Мої")
	c.want(m, "[🤔 Цікаво · 1]", "[✍️ Подаюсь · 2]", "!Подав ·")
	c.press(m, "✍️")
	c.press(m, "🎟 ⏰")
	c.want(m, "urgent", "Подаюсь · 1 з 2", "Статус: <b>подаюсь</b>")
	c.press(m, "📨 Подав")
	c.want(m, "Заявок цього місяця: <b>1</b>", "[🎉 Прийняли]")
	c.press(m, "⬅️ Подаюсь")
	c.press(m, "⬅️ Мої")
	c.want(m, "[📨 Подав · 1]")
	c.press(m, "⬅️ Меню")
	c.press(m, "📊")
	c.press(m, "⬅️ Меню")
	c.press(m, "❓")
	if c.sent != 1 || len(c.msgs) != 1 {
		t.Fatalf("%d messages were sent, %d are in the chat, want one", c.sent, len(c.msgs))
	}
	// A new /menu replaces the old one.
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.msgs[m+1]; !ok || len(c.msgs) != 1 {
		t.Fatalf("messages: %v", c.msgs)
	}
}

func TestMenuFromTheDigestKeepsTheDigest(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	c := newChat(t, w)
	d, err := buildDigest(ctx, w.svc, tuesday, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.b.tg.SendKB(ctx, 1, d.Text, d.KB, false); err != nil {
		t.Fatal(err)
	}
	c.press(101, "☰ Меню")
	c.want(102, "[🆕 Нове")
	c.press(101, fmt.Sprintf("#%d", w.ids["strong"]))
	c.want(102, "strong", "[☰ Меню]")
	c.press(102, "☰ Меню")
	c.want(102, "[🆕 Нове")
	c.want(101, "[☰ Меню]", "Радар ·")
	if len(c.msgs) != 2 {
		t.Fatalf("%d messages, want the digest and the working one", len(c.msgs))
	}
}

func TestMenuEditErrors(t *testing.T) {
	ctx := context.Background()
	c := newChat(t, newWorld(t, tuesday))
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	c.press(101, "💙")
	if _, err := c.b.tap(ctx, 101, "g:m"); err != nil {
		t.Fatalf("a double tap is not an error: %v", err)
	}
	c.answer = "Too Many Requests: retry after 3"
	if _, err := c.b.tap(ctx, 101, "g:h"); err == nil || c.sent != 1 {
		t.Fatalf("a temporary error must not send a second menu: %v, sent %d", err, c.sent)
	}
	c.answer = "message can't be edited"
	if _, err := c.b.tap(ctx, 101, "g:h"); err != nil || c.sent != 2 {
		t.Fatalf("a message that cannot be edited: %v, sent %d", err, c.sent)
	}
	c.answer = ""
	for _, data := range []string{"", "g:", "g:l", "g:l:z:0", "g:l:n:x", "c:", "c:x", "c:999999", "c:1@", "c:1@z1", "c:1@n", "c:1@n-5", "c:1@n999", "s:1", "s:1:new",
		"g:l:n:-9", "g:l:n:9999999", "y:@n1", "r:1:zz@n0", "@", "menu:1"} {
		_, _ = c.b.tap(ctx, 102, data) // must not panic
	}
}

func TestMenuPagesAndNeighbours(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	for i := range 11 { // with "strong" and "grant": 13 cards, 3 pages
		if _, err := w.st.DB().Exec(`INSERT INTO opportunities (title, type, fit_score, created_at, updated_at) VALUES (?, 'job', ?, 'x', 'x')`,
			fmt.Sprintf("Job %02d", i), 99-i); err != nil {
			t.Fatal(err)
		}
	}
	c := newChat(t, w)
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	const m = 101
	c.press(m, "🆕")
	c.want(m, "1–6 з 13", "[Далі ▶️]", "![◀️ Раніше]")
	c.press(m, "Далі")
	c.press(m, "Далі")
	c.want(m, "13–13 з 13", "![Далі ▶️]", "[◀️ Раніше]")
	c.press(m, "◀️ Раніше")
	c.want(m, "7–12 з 13", "Job 06")
	c.press(m, "💼 Job 06")
	c.press(m, "◀️ Попередня")
	c.want(m, "Job 05", "Нове · 6 з 13")
	c.press(m, "⬅️ Нове") // back to the page where this card is
	c.want(m, "1–6 з 13")
	seen := map[string]bool{}
	c.press(m, "💼 Job 00")
	for {
		title, _, _ := strings.Cut(c.msgs[m].Text, "з 13")
		seen[title] = true
		if !strings.Contains(fmt.Sprint(c.msgs[m].KB), "Наступна") {
			break
		}
		c.press(m, "Наступна")
	}
	if len(seen) != 13 {
		t.Fatalf("walked through %d cards of 13", len(seen))
	}
	if _, err := c.b.tap(ctx, m, "g:l:n:99"); err != nil { // the list became shorter
		t.Fatal(err)
	}
	c.want(m, "13–13 з 13")
}

// Old messages keep their buttons for ever: "Так" under one must not undo "подав".
func TestOldAnswerDoesNotUndoApplied(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	c := newChat(t, w)
	id := w.ids["strong"]
	if err := w.svc.SetStatus(ctx, id, "applied", ""); err != nil {
		t.Fatal(err)
	}
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"y", "m"} {
		if toast, err := c.b.tap(ctx, 101, fmt.Sprintf("%s:%d", a, id)); err != nil || toast != "Вже: подав" {
			t.Fatalf("%s: %q %v", a, toast, err)
		}
	}
	card, err := c.b.card(ctx, id)
	if err != nil || card.Status != "applied" {
		t.Fatalf("status %s, %v", card.Status, err)
	}
	c.press(101, "↩️ Ще не подав")
	if card, _ = c.b.card(ctx, id); card.Status != "applying" {
		t.Fatalf("status %s", card.Status)
	}
}

// A stale button must not overwrite an answer given later by text or on the web board.
func TestStaleButtonsChangeNothing(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	c := newChat(t, w)
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	id := w.ids["strong"]
	for _, x := range []struct{ now, data string }{
		{"applied", "n:%d"}, {"applied", "r:%d:p"}, {"accepted", "r:%d:t"}, {"rejected", "t:%d"},
		{"accepted", "s:%d:applied"}, {"skipped", "s:%d:applying"}, {"new", "s:%d:accepted"}, {"skipped", "t:%d"},
	} {
		if err := w.svc.SetStatus(ctx, id, x.now, "причина"); err != nil {
			t.Fatal(err)
		}
		toast, err := c.b.tap(ctx, 101, fmt.Sprintf(x.data, id))
		if err != nil || !strings.HasPrefix(toast, "Вже: ") {
			t.Errorf("%s on %s: toast %q, %v", x.data, x.now, toast, err)
		}
		if card, _ := c.b.card(ctx, id); card.Status != x.now {
			t.Errorf("%s changed %s to %s", x.data, x.now, card.Status)
		}
		if strings.Contains(c.msgs[101].Text, "чому?") {
			t.Errorf("%s on %s asks for a reason", x.data, x.now)
		}
	}
}

func TestAppliedByMistake(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	c := newChat(t, w)
	id := w.ids["strong"]
	on, err := w.svc.Remind(ctx, id, "20.12")
	if err != nil {
		t.Fatal(err)
	}
	tap := func(data string) {
		t.Helper()
		if _, err := c.b.tap(ctx, 101, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	applied := func() int {
		s, err := w.svc.Stats(ctx, 30)
		if err != nil {
			t.Fatal(err)
		}
		return s.AppliedThisMonth
	}
	tap(fmt.Sprintf("y:%d", id))
	for range 3 {
		tap(fmt.Sprintf("s:%d:applied", id))
	}
	if _, err := w.svc.DueReminders(ctx); err != nil { // the bot does it every 5 minutes: cancels the reminder
		t.Fatal(err)
	}
	if applied() != 1 || w.svc.PendingReminder(ctx, id) != "" {
		t.Fatalf("applied %d, reminder %q", applied(), w.svc.PendingReminder(ctx, id))
	}
	tap(fmt.Sprintf("s:%d:applying", id))
	if applied() != 0 || w.svc.PendingReminder(ctx, id) != on {
		t.Fatalf("after undo: applied %d, reminder %q, want 0 and %s", applied(), w.svc.PendingReminder(ctx, id), on)
	}
	tap(fmt.Sprintf("s:%d:applied", id))
	if applied() != 1 {
		t.Fatalf("applied again: %d", applied())
	}
	var events int
	if err := w.st.DB().QueryRow(`SELECT COUNT(*) FROM status_events WHERE opportunity_id = ?`, id).Scan(&events); err != nil || events != 4 {
		t.Fatalf("%d status events, want 4: a repeated tap is not an event (%v)", events, err)
	}
}

func TestReminderButton(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	c := newChat(t, w)
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	id := w.ids["strong"]
	_, _ = c.b.tap(ctx, 101, fmt.Sprintf("m:%d", id))
	on, err := w.svc.Remind(ctx, id, "20.12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.b.tap(ctx, 101, fmt.Sprintf("m:%d", id)); err != nil || w.svc.PendingReminder(ctx, id) != on {
		t.Fatalf("a second «Може» moved the reminder: %q, %v", w.svc.PendingReminder(ctx, id), err)
	}
	late := w.ids["summer"]
	if _, err := w.st.DB().Exec(`UPDATE opportunities SET deadline = '2026-12-01' WHERE id = ?`, late); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"t", "m"} {
		if _, err := c.b.tap(ctx, 101, fmt.Sprintf("%s:%d", a, late)); err != nil || w.svc.PendingReminder(ctx, late) != "" {
			t.Fatalf("%s: a reminder after the deadline is never sent, do not promise it (%v)", a, err)
		}
		c.want(101, "!Нагадай")
	}
}

// The list on the screen is old: the way on starts from where the card is now.
func TestNeighbourAfterTheListChanged(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	for i := range 9 {
		if _, err := w.st.DB().Exec(`INSERT INTO opportunities (title, type, fit_score, created_at, updated_at) VALUES (?, 'job', ?, 'x', 'x')`,
			fmt.Sprintf("Job %02d", i), 99-i); err != nil {
			t.Fatal(err)
		}
	}
	c := newChat(t, w)
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	c.press(101, "🆕")
	if _, err := w.st.DB().Exec(`INSERT INTO status_events (opportunity_id, status, created_at)
		SELECT id, 'interested', 'x' FROM opportunities WHERE title IN ('Job 00', 'Job 01', 'Job 02')`); err != nil {
		t.Fatal(err)
	}
	c.press(101, "💼 Job 04")
	c.press(101, "✅ Так")
	c.press(101, "Наступна")
	c.want(101, "Job 05")
}

func TestShortTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Стажування: Real Estate Intern": "Real Estate Intern", "Стипендійна програма «Рух»": "«Рух»",
		"Стажування у Канаді": "Стажування у Канаді", "Стажування ": "Стажування ", "Netflix": "Netflix",
	} {
		if got := shortTitle(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// /top longer than one message: the menu must not eat a part of it.
func TestLongListIsNotTheWorkingMessage(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	for i := range 40 {
		if _, err := w.st.DB().Exec(`INSERT INTO opportunities (title, type, link, fit_score, created_at, updated_at) VALUES (?, 'job', ?, 70, 'x', 'x')`,
			fmt.Sprintf("Job %02d %s", i, strings.Repeat("а", 50)), "https://x.example/"+strings.Repeat("b", 150)); err != nil {
			t.Fatal(err)
		}
	}
	c := newChat(t, w)
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.b.tap(ctx, 50, "all"); err != nil {
		t.Fatal(err)
	}
	parts := len(c.msgs) - 1
	if parts < 2 {
		t.Fatalf("%d parts, the test needs a long list", parts)
	}
	last := c.next
	c.press(last, "☰ Меню")
	c.press(c.next, "🆕")
	if err := c.b.menuSend(ctx); err != nil {
		t.Fatal(err)
	}
	c.want(last, "[☰ Меню]", "Job")
	if len(c.msgs) != parts+1 {
		t.Fatalf("%d messages, want %d parts and one menu", len(c.msgs), parts)
	}
	// An edit that fails for a while: a card from the digest still opens.
	c.answer = "Too Many Requests: retry after 3"
	if _, err := c.b.tap(ctx, 50, fmt.Sprintf("o:%d", w.ids["strong"])); err != nil {
		t.Fatal(err)
	}
	c.want(c.next, "strong")
	if len(c.msgs) != parts+1 {
		t.Fatalf("%d messages after a failed edit", len(c.msgs))
	}
}
