package main

import (
	"context"
	"fmt"
	"html"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/telegram"
)

// The menu lives in one message: home -> list -> card -> back, every tap edits it.
//
// Callback data: "g:h" home, "g:m" my cards, "g:s" stats, "g:?" help, "g:l:n:2" page 2 of
// list n, "c:ID" open a card in the same message, "menu" = the menu from another message
// (the digest), which must stay as it is. Every card button may end with "@n12": opened
// from list n, place 12. It is how the card finds its neighbours and the way back.

const (
	pageSize     = 6
	menuDeadline = 30 // days ahead in "Дедлайни", as on the web board
)

type cardList struct{ code, icon, name, empty string }

// The lists of the web board, in the same order.
var cardLists = []cardList{
	{"n", "🆕", "Нове", "Нових сильних карток нема."},
	{"w", "👀", "Слабший збіг", "Тут порожньо."},
	{"i", "🤔", "Цікаво", "Тут порожньо."},
	{"a", "✍️", "Подаюсь", "Тут порожньо."},
	{"p", "📨", "Подав", "Тут порожньо."},
	{"k", "🎉", "Прийняли", "Тут порожньо."},
	{"x", "😔", "Відмовили", "Тут порожньо."},
	{"d", "📅", "Дедлайни", "За 30 днів дедлайнів нема."},
}

var mineLists = []string{"i", "a", "p", "k", "x"}

var typeIcons = map[string]string{"job": "💼", "internship": "🎓", "grant": "🏅", "event": "🎟", "practice": "🔧", "other": "✨"}

var menuCommands = []telegram.Command{
	{Command: "menu", Description: "Меню: нове, мої, дедлайни"},
	{Command: "top", Description: "Усі відкриті картки одним списком"},
	{Command: "label", Description: "Розмітка: навчити радар"},
	{Command: "stats", Description: "Статистика за 30 днів"},
	{Command: "ml", Description: "Якість моделі"},
	{Command: "help", Description: "Як відповідати текстом"},
}

func listByCode(code string) (cardList, bool) {
	i := slices.IndexFunc(cardLists, func(l cardList) bool { return l.code == code })
	if i < 0 {
		return cardList{}, false
	}
	return cardLists[i], true
}

// parent is the screen a list was opened from.
func (l cardList) parent() string {
	switch {
	case l.code == "w":
		return "g:l:n:0"
	case slices.Contains(mineLists, l.code):
		return "g:m"
	}
	return "g:h"
}

// place is where a card was opened from; the zero value = not from a list.
type place struct {
	list cardList
	pos  int
}

func parsePlace(s string) place {
	if s == "" {
		return place{}
	}
	l, ok := listByCode(s[:1])
	pos, err := strconv.Atoi(s[1:])
	if !ok || err != nil || pos < 0 {
		return place{}
	}
	return place{l, pos}
}

// tag is the end of the callback data of the card's buttons.
func (p place) tag() string {
	if p.list.code == "" {
		return ""
	}
	return fmt.Sprintf("@%s%d", p.list.code, p.pos)
}

// lists returns the cards of every list by its code.
func (b *bot) lists(ctx context.Context) (map[string][]opps.Card, error) {
	cards, err := b.svc.Board(ctx)
	if err != nil {
		return nil, err
	}
	m := map[string][]opps.Card{}
	for _, c := range cards {
		code := ""
		switch c.Status {
		case "new", "seen":
			if code = "w"; c.Strong() {
				code = "n"
			}
		case "interested":
			code = "i"
		case "applying":
			code = "a"
		case "applied":
			code = "p"
		case "accepted":
			code = "k"
		case "rejected":
			code = "x"
		}
		m[code] = append(m[code], c)
	}
	m["d"], err = b.svc.Deadlines(ctx, menuDeadline)
	return m, err
}

func button(text, data string) telegram.Button { return telegram.Button{Text: text, Data: data} }

func counted(l cardList, n int) string { return fmt.Sprintf("%s %s · %d", l.icon, l.name, n) }

// screen renders a "g:..." screen.
func (b *bot) screen(ctx context.Context, data string) (string, [][]telegram.Button, error) {
	home := []telegram.Button{button("⬅️ Меню", "g:h")}
	switch data {
	case "g:s":
		return tgStats(ctx, b.svc), [][]telegram.Button{home}, nil
	case "g:?":
		return tgHelp, [][]telegram.Button{home}, nil
	}
	lists, err := b.lists(ctx)
	if err != nil {
		return "", nil, err
	}
	switch data {
	case "g:h":
		mine := 0
		for _, code := range mineLists {
			mine += len(lists[code])
		}
		text := "📡 <b>Радар</b>\n"
		for _, c := range lists["d"] { // the nearest thing he has decided to do
			if c.Status == "interested" || c.Status == "applying" {
				text += "\nНайближчий дедлайн у роботі:\n" + cardLine(c)
				break
			}
		}
		fresh, _ := listByCode("n")
		dates, _ := listByCode("d")
		return text, [][]telegram.Button{
			{button(counted(fresh, len(lists["n"])), "g:l:n:0")},
			{button(fmt.Sprintf("💙 Мої · %d", mine), "g:m"), button(counted(dates, len(lists["d"])), "g:l:d:0")},
			{button("📊 Статистика", "g:s"), button("❓ Допомога", "g:?")},
		}, nil
	case "g:m":
		var kb [][]telegram.Button
		for _, code := range mineLists {
			if n := len(lists[code]); n > 0 {
				l, _ := listByCode(code)
				kb = append(kb, []telegram.Button{button(counted(l, n), "g:l:"+code+":0")})
			}
		}
		text := "💙 <b>Мої</b>"
		if len(kb) == 0 {
			text += "\n\nТут з'являться картки, на які ти відповів «Так» або «Може»."
		}
		return text, append(kb, home), nil
	}
	parts := strings.Split(data, ":")
	if len(parts) != 4 || parts[1] != "l" {
		return "", nil, fmt.Errorf("невідома кнопка")
	}
	l, ok := listByCode(parts[2])
	page, err := strconv.Atoi(parts[3])
	if !ok || err != nil {
		return "", nil, fmt.Errorf("невідома кнопка")
	}
	text, kb := listScreen(l, lists[l.code], page)
	if l.code == "n" && len(lists["w"]) > 0 {
		weak, _ := listByCode("w")
		kb = append(kb, []telegram.Button{button(counted(weak, len(lists["w"])), "g:l:w:0")})
	}
	back := "⬅️ Меню"
	switch l.parent() {
	case "g:m":
		back = "⬅️ Мої"
	case "g:l:n:0":
		back = "⬅️ Нове"
	}
	return text, append(kb, []telegram.Button{button(back, l.parent())}), nil
}

// listScreen is one page of a list: a button per card. The list may have become shorter
// since the button was made, so the page is moved into range.
func listScreen(l cardList, cards []opps.Card, page int) (string, [][]telegram.Button) {
	title := fmt.Sprintf("%s <b>%s</b>", l.icon, l.name)
	if len(cards) == 0 {
		return title + "\n\n" + l.empty, nil
	}
	last := (len(cards) - 1) / pageSize
	page = max(0, min(page, last))
	from, to := page*pageSize, min((page+1)*pageSize, len(cards))
	var kb [][]telegram.Button
	for i, c := range cards[from:to] {
		kb = append(kb, []telegram.Button{button(cardTitle(c), fmt.Sprintf("c:%d@%s%d", c.ID, l.code, from+i))})
	}
	if last == 0 {
		return fmt.Sprintf("%s · %d", title, len(cards)), kb
	}
	var nav []telegram.Button
	if page > 0 {
		nav = append(nav, button("◀️ Раніше", fmt.Sprintf("g:l:%s:%d", l.code, page-1)))
	}
	if page < last {
		nav = append(nav, button("Далі ▶️", fmt.Sprintf("g:l:%s:%d", l.code, page+1)))
	}
	return fmt.Sprintf("%s · %d–%d з %d", title, from+1, to, len(cards)), append(kb, nav)
}

// cardTitle is the button of a card. Telegram cuts long buttons, so the date comes first.
func cardTitle(c opps.Card) string {
	s := typeIcons[c.Type] + " "
	open := !slices.Contains([]string{"applied", "accepted", "rejected"}, c.Status)
	if t, err := time.Parse("2006-01-02", c.Deadline); err == nil && open && c.DaysLeft != nil {
		switch left := *c.DaysLeft; {
		case left < 0:
			s += "минув " + t.Format("02.01")
		case left == 0:
			s += "⏰ сьогодні"
		case left <= 3:
			s += "⏰ " + t.Format("02.01")
		default:
			s += t.Format("02.01")
		}
		s += " · "
	}
	return s + clip(shortTitle(c.Title), 60)
}

// shortTitle drops the word that the type icon already says: about 30 letters fit on a phone.
func shortTitle(t string) string {
	for _, p := range []string{"Стажування: ", "Стажування ", "Стипендійна програма ", "Стипендія "} {
		if rest, ok := strings.CutPrefix(t, p); ok {
			if r, _ := utf8.DecodeRuneInString(rest); unicode.IsUpper(r) || r == '«' { // not "у Канаді"
				return rest
			}
		}
	}
	return t
}

// cardButtons: the answers that make sense for the card's status.
func cardButtons(c opps.Card, from place) [][]telegram.Button {
	mark := func(on bool, s string) string {
		if on {
			return s + " ✓"
		}
		return s
	}
	btn := func(text, action string) telegram.Button {
		name, arg, _ := strings.Cut(action, ":")
		data := fmt.Sprintf("%s:%d", name, c.ID)
		if arg != "" {
			data += ":" + arg
		}
		return button(text, data+from.tag())
	}
	switch c.Status {
	case "applied", "accepted", "rejected":
		return [][]telegram.Button{
			{btn(mark(c.Status == "accepted", "🎉 Прийняли"), "s:accepted"), btn(mark(c.Status == "rejected", "😔 Відмовили"), "s:rejected")},
			{btn("↩️ Ще не подав", "s:applying")},
		}
	}
	kb := [][]telegram.Button{{
		btn(mark(c.Status == "applying", "✅ Так"), "y"),
		btn(mark(c.Status == "interested", "🤔 Може"), "m"),
		btn(mark(c.Status == "skipped", "❌ Ні"), "n"),
	}}
	var row []telegram.Button
	if c.Status == "applying" {
		row = append(row, btn("📨 Подав", "s:applied"))
	}
	if c.Status != "skipped" && (c.DaysLeft == nil || *c.DaysLeft >= 0) { // others are never sent
		row = append(row, btn("⏰ Нагадай", "t"))
	}
	if len(row) > 0 {
		kb = append(kb, row)
	}
	return kb
}

// cardNav: previous / next card of the list and the way back. An answer can take the card
// out of its list; then the card that moved into its place is the next one.
// here is the card's place now: the list may have changed since the button was made.
func (b *bot) cardNav(ctx context.Context, id int64, from place) (here place, where string, kb [][]telegram.Button, err error) {
	if from.list.code == "" {
		return from, "", [][]telegram.Button{{button("☰ Меню", "g:h")}}, nil
	}
	lists, err := b.lists(ctx)
	if err != nil {
		return from, "", nil, err
	}
	cards := lists[from.list.code]
	pos := min(from.pos, len(cards))
	prev, next := pos-1, pos
	if i := slices.IndexFunc(cards, func(c opps.Card) bool { return c.ID == id }); i >= 0 {
		pos, prev, next = i, i-1, i+1
		where = fmt.Sprintf("%s · %d з %d", from.list.name, i+1, len(cards))
	}
	var row []telegram.Button
	open := func(i int) string { return fmt.Sprintf("c:%d%s", cards[i].ID, place{from.list, i}.tag()) }
	if prev >= 0 {
		row = append(row, button("◀️ Попередня", open(prev)))
	}
	if next < len(cards) {
		row = append(row, button("Наступна ▶️", open(next)))
	}
	if len(row) > 0 {
		kb = append(kb, row)
	}
	back := button("⬅️ "+from.list.name, fmt.Sprintf("g:l:%s:%d", from.list.code, pos/pageSize))
	return place{from.list, pos}, where, append(kb, []telegram.Button{back}), nil
}

// cardScreen is a card with its buttons. note = the result of the last tap; without one the
// card says what is already decided. answers replaces the usual answer buttons.
func (b *bot) cardScreen(ctx context.Context, id int64, from place, note string, answers [][]telegram.Button) (string, [][]telegram.Button, error) {
	c, err := b.card(ctx, id)
	if err != nil {
		return "", nil, err
	}
	from, where, nav, err := b.cardNav(ctx, id, from)
	if err != nil {
		return "", nil, err
	}
	if note == "" && c.Status != "new" && c.Status != "seen" {
		note = "Статус: <b>" + statusUA[c.Status] + "</b>"
		if on := b.svc.PendingReminder(ctx, id); on != "" && (c.Status == "interested" || c.Status == "applying") {
			note += " · ⏰ нагадаю " + humanDate(on)
		}
	}
	text := cardView(c, note)
	if where != "" {
		text = "<i>" + html.EscapeString(where) + "</i>\n" + text
	}
	if answers == nil {
		answers = cardButtons(c, from)
	}
	return text, append(slices.Clone(answers), nav...), nil
}

func isMenuCmd(m *telegram.Message) bool {
	word, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(m.Text)), " ")
	word, _, _ = strings.Cut(word, "@")
	return word == "/menu" || word == "/start"
}

// menuSend answers /menu with a new message at the bottom of the chat.
func (b *bot) menuSend(ctx context.Context) error {
	text, kb, err := b.screen(ctx, "g:h")
	if err != nil {
		return err
	}
	return b.sendWork(ctx, text, kb)
}

// sendWork sends a new working message and removes the old one: there is only one.
func (b *bot) sendWork(ctx context.Context, text string, kb [][]telegram.Button) error {
	last, err := b.st.GetKV(ctx, workMsgKey)
	if err != nil {
		return err
	}
	id, err := b.tg.SendKB(ctx, b.chatID, text, kb, true)
	if err != nil {
		return err
	}
	if err := b.st.SetKV(ctx, workMsgKey, strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	if old, _ := strconv.ParseInt(last, 10, 64); old > 0 && old != id {
		if err := b.tg.Delete(ctx, b.chatID, old); err != nil && !telegram.MessageGone(err) {
			fmt.Fprintln(os.Stderr, "tg: old message:", err)
		}
	}
	return nil
}

// replace changes the tapped message. If it cannot be edited any more, a new one is sent.
func (b *bot) replace(ctx context.Context, msgID int64, text string, kb [][]telegram.Button) error {
	err := b.tg.Edit(ctx, b.chatID, msgID, text, kb)
	if telegram.MessageGone(err) {
		return b.sendWork(ctx, text, kb)
	}
	return err
}
