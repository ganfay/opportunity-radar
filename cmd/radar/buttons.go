package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ganfay/opportunity-radar/internal/google"
	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/store"
	"github.com/ganfay/opportunity-radar/internal/telegram"
)

// Inline buttons. Callback data: "o:ID" open card from another message, "y:ID" так
// (applying), "m:ID" може (interested + reminder), "n:ID" ні (ask reason), "r:ID:k" skip
// with reason k, "t:ID" remind, "s:ID:status" the steps after "так", "all" = /top.
// The menu adds its own (menu.go). Old messages keep their buttons: never reuse a code.

var skipReasons = []struct{ key, text string }{
	{"p", "не мій профіль"}, {"t", "нема часу"}, {"a", "вік / умови"}, {"o", "інше"},
}

var formatUA = map[string]string{"remote": "онлайн", "offline": "офлайн", "hybrid": "гібрид"}

// validFrom: the statuses in which each button is shown.
var validFrom = map[string][]string{
	"y": openAnswers, "m": openAnswers, "n": openAnswers, "r": openAnswers,
	"t":          {"new", "seen", "interested", "applying"},
	"s:applied":  {"applying", "applied"},
	"s:accepted": {"applied", "accepted", "rejected"}, "s:rejected": {"applied", "accepted", "rejected"},
	"s:applying": {"applied", "accepted", "rejected", "applying"},
}

var openAnswers = []string{"new", "seen", "interested", "applying", "skipped"}

// cardView is one card opened from the digest; note is the result of the last tap.
func cardView(c opps.Card, note string) string {
	title := html.EscapeString(c.Title)
	if c.Link != "" {
		title = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(c.Link), title)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>#%d</b> %s\n", c.ID, title)
	if c.Deadline != "" {
		fmt.Fprintf(&b, "📅 до %s", dayDate(c.Deadline))
		if c.DaysLeft != nil {
			fmt.Fprintf(&b, " · %d дн.", *c.DaysLeft)
		}
		b.WriteString("\n")
	}
	if c.EventStart != "" {
		b.WriteString("🗓 " + eventWhen(c) + "\n")
	}
	if c.Org != "" {
		b.WriteString("🏢 " + html.EscapeString(clip(c.Org, 60)) + "\n")
	}
	if c.Format != "" {
		b.WriteString("📍 " + html.EscapeString(clip(cmp.Or(formatUA[c.Format], c.Format), 60)) + "\n")
	}
	if c.Summary != "" {
		b.WriteString("\n" + html.EscapeString(clip(c.Summary, 400)) + "\n")
	}
	var why []string // folded: one tap opens it
	for _, r := range c.FitReasons {
		why = append(why, "💡 "+html.EscapeString(clip(r, 150)))
	}
	for _, m := range c.Missing {
		why = append(why, "⚠️ "+html.EscapeString(clip(m, 150)))
	}
	if len(why) > 0 {
		b.WriteString("\n<blockquote expandable><b>Чому радар це показав</b>\n" + strings.Join(why, "\n") + "</blockquote>\n")
	}
	if note != "" {
		b.WriteString("\n" + note)
	} else {
		b.WriteString("\n<b>Подаєш?</b>")
	}
	return b.String()
}

// toCalendar puts the card into the KSE calendar once: a timed event when the exact
// time is known (event_start), and an all-day deadline when there is a separate
// deadline day. Event ids are stored comma-separated. Returns a line for the card.
func (b *bot) toCalendar(ctx context.Context, id int64) string {
	if b.gcal == nil {
		return ""
	}
	if b.svc.CalendarEvent(ctx, id) != "" {
		return "\n📅 вже в календарі"
	}
	c, err := b.card(ctx, id)
	if err != nil {
		return ""
	}
	desc := c.Summary
	if c.Link != "" {
		desc += "\n\n" + c.Link
	}
	desc += fmt.Sprintf("\n\nOpportunity Radar #%d", c.ID)
	var ids, lines []string
	fail := func(err error) string {
		fmt.Fprintln(os.Stderr, "tg: calendar:", err)
		return "\n⚠️ календар: " + html.EscapeString(clip(err.Error(), 100))
	}
	// each created event is saved at once: if the next one fails, "Ні" can still delete it
	// and a retry does not create it twice
	keep := func(ev string) error {
		ids = append(ids, ev)
		return b.svc.SetCalendarEvent(ctx, id, strings.Join(ids, ","))
	}
	if c.EventStart != "" {
		ev, err := b.gcal.AddEvent(ctx, google.Event{Title: "📍 " + c.Title, Start: c.EventStart, End: c.EventEnd, Description: desc})
		if err != nil {
			return fail(err)
		}
		if err := keep(ev); err != nil {
			return fail(err)
		}
		lines = append(lines, "📅 подія "+eventWhen(c)+" — у календарі")
	}
	if c.Deadline != "" && !strings.HasPrefix(c.EventStart, c.Deadline) {
		ev, err := b.gcal.AddDeadline(ctx, google.Deadline{Title: "⏰ Дедлайн: " + c.Title, Date: c.Deadline, Description: desc})
		if err != nil {
			return fail(err)
		}
		if err := keep(ev); err != nil {
			return fail(err)
		}
		lines = append(lines, "📅 дедлайн "+dayDate(c.Deadline)+" — у календарі")
	}
	if len(ids) == 0 {
		return ""
	}
	return "\n" + strings.Join(lines, "\n")
}

// eventWhen: "12.12 (сб) 19:00–21:00".
func eventWhen(c opps.Card) string {
	d, t, _ := strings.Cut(c.EventStart, " ")
	s := dayDate(d) + " " + t
	if c.EventEnd != "" {
		s += "–" + c.EventEnd
	}
	return s
}

// fromCalendar removes the card's events (the student said "Ні").
func (b *bot) fromCalendar(ctx context.Context, id int64) string {
	evs := b.svc.CalendarEvent(ctx, id)
	if b.gcal == nil || evs == "" {
		return ""
	}
	ids := strings.Split(evs, ",")
	for len(ids) > 0 {
		if err := b.gcal.DeleteEvent(ctx, ids[0]); err != nil {
			fmt.Fprintln(os.Stderr, "tg: calendar:", err)
			return "\n⚠️ не зміг прибрати з календаря, видали подію вручну"
		}
		ids = ids[1:]
		if err := b.svc.SetCalendarEvent(ctx, id, strings.Join(ids, ",")); err != nil {
			fmt.Fprintln(os.Stderr, "tg: calendar:", err)
			return ""
		}
	}
	return "\n📅 прибрав з календаря"
}

func (b *bot) card(ctx context.Context, id int64) (opps.Card, error) {
	cs, err := b.svc.Cards(ctx, id)
	if err != nil {
		return opps.Card{}, err
	}
	if len(cs) == 0 {
		return opps.Card{}, fmt.Errorf("картки #%d нема", id)
	}
	return cs[0], nil
}

// callback handles a button tap. Only taps from the owner's chat count.
func (b *bot) callback(ctx context.Context, q *telegram.CallbackQuery) {
	if q.Message == nil || q.Message.Chat.ID != b.chatID || q.From.ID != b.chatID {
		_ = b.tg.AnswerCallback(ctx, q.ID, "")
		return
	}
	toast, err := b.tap(ctx, q.Message.MessageID, q.Data)
	if err != nil {
		toast = "⚠️ " + clip(shortErr(err), 150)
		fmt.Fprintln(os.Stderr, "tg: button:", err)
	}
	_ = b.tg.AnswerCallback(ctx, q.ID, toast)
}

const workMsgKey = "tg_work_msg"

// show puts text into the one "working" message instead of sending a new message for
// every tap. The working message is reused while it is the tapped one or below it (so
// the student sees it change); otherwise a new one replaces it.
func (b *bot) show(ctx context.Context, tapped int64, text string, kb [][]telegram.Button) error {
	if utf8.RuneCountInString(text) > telegram.MaxText {
		// Several messages: not the working one, or the next tap would remove only a part.
		_, err := b.tg.SendKB(ctx, b.chatID, text, kb, true)
		return err
	}
	last, err := b.st.GetKV(ctx, workMsgKey)
	if err != nil {
		return err
	}
	if id, _ := strconv.ParseInt(last, 10, 64); id >= tapped {
		// Any failure (deleted, too many requests): try a new message, it replaces the old one.
		if err := b.tg.Edit(ctx, b.chatID, id, text, kb); err == nil {
			return nil
		}
	}
	return b.sendWork(ctx, text, kb)
}

func (b *bot) tap(ctx context.Context, msgID int64, data string) (string, error) {
	if strings.HasPrefix(data, "L:") {
		return b.labelTap(ctx, msgID, data)
	}
	if data == "all" {
		return "", b.show(ctx, msgID, tgTop(ctx, b.svc), [][]telegram.Button{{button("☰ Меню", "menu")}})
	}
	if data == "menu" || strings.HasPrefix(data, "g:") {
		put := b.replace
		if data == "menu" { // from the digest: it stays
			data, put = "g:h", b.show
		}
		text, kb, err := b.screen(ctx, data)
		if err != nil {
			return "", err
		}
		return "", put(ctx, msgID, text, kb)
	}
	data, tag, _ := strings.Cut(data, "@")
	from := parsePlace(tag)
	parts := strings.Split(data, ":")
	if len(parts) < 2 {
		return "", fmt.Errorf("невідома кнопка")
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", fmt.Errorf("невідома кнопка")
	}
	edit := func(note string, kb [][]telegram.Button) error {
		text, kb, err := b.cardScreen(ctx, id, from, note, kb)
		if err != nil {
			return err
		}
		return b.replace(ctx, msgID, text, kb)
	}
	// Buttons stay in the chat for ever, and he also answers by text and on the web board. A
	// button works only from the statuses it is shown for, so an old one cannot undo "подав".
	var was opps.Card
	if action := parts[0]; strings.Contains("ymnrts", action) && action != "" {
		if was, err = b.card(ctx, id); err != nil {
			return "", err
		}
		if action == "s" {
			action += ":" + strings.Join(parts[2:], ":")
		}
		valid, ok := validFrom[action]
		if !ok {
			return "", fmt.Errorf("невідома кнопка")
		}
		if !slices.Contains(valid, was.Status) {
			return "Вже: " + statusUA[was.Status], edit("", nil)
		}
	}
	// move is atomic: false = the status has changed since the check above.
	move := func(to, reason string) (bool, error) {
		err := b.svc.MoveStatus(ctx, id, was.Status, to, reason)
		if errors.Is(err, opps.ErrStatusChanged) {
			return false, nil
		}
		return err == nil, err
	}
	const changed = "Статус щойно змінився"
	late := was.DaysLeft != nil && *was.DaysLeft < 0
	switch parts[0] {
	case "x": // 🎲 / weekly review under the digest: a label only, the card status does not change
		if len(parts) < 3 || (parts[2] != "0" && parts[2] != "1") {
			return "", fmt.Errorf("невідома кнопка")
		}
		l := int(parts[2][0] - '0')
		origin := "explore" // random: an unbiased sample of what the filter hides
		if len(parts) > 3 && parts[3] == "r" {
			origin = "review" // the closest calls: not random
		}
		if err := b.svc.SetLabelFrom(ctx, id, 0, &l, origin); err != nil {
			return "", err
		}
		if l == 1 {
			return fmt.Sprintf("👍 #%d: модель помилилась, вночі виправиться", id), nil
		}
		return fmt.Sprintf("👎 #%d: модель мала рацію", id), nil
	case "o":
		text, kb, err := b.cardScreen(ctx, id, place{}, "", nil)
		if err != nil {
			return "", err
		}
		return "", b.show(ctx, msgID, text, kb)
	case "c":
		return "", edit("", nil)
	case "s":
		if len(parts) < 3 {
			return "", fmt.Errorf("невідома кнопка")
		}
		to := parts[2]
		notes := map[string]string{"applying": "✅ подаюсь", "applied": "📨 <b>Подав!</b>", "accepted": "🎉 <b>Прийняли!</b>", "rejected": "😔 Відмовили. Буває, далі."}
		note, ok := notes[to]
		if !ok {
			return "", fmt.Errorf("невідома кнопка")
		}
		if ok, err := move(to, ""); err != nil {
			return "", err
		} else if !ok {
			return changed, edit("", nil)
		}
		if to == "applying" { // the reminder was cancelled when he pressed "Подав"
			on, err := b.svc.RestoreReminder(ctx, id)
			if err != nil {
				return "", err
			}
			if on != "" {
				note += " · ⏰ нагадаю " + humanDate(on)
			}
		}
		if to == "applied" {
			if s, err := b.svc.Stats(ctx, 30); err == nil {
				note += fmt.Sprintf("\n🚀 Заявок цього місяця: <b>%d</b>", s.AppliedThisMonth)
			}
		}
		return statusUA[to], edit(note, nil)
	case "y":
		if ok, err := move("applying", ""); err != nil {
			return "", err
		} else if !ok {
			return changed, edit("", nil)
		}
		return "✅ подаюсь", edit("✅ <b>Так</b> → подаюсь. Коли подаси, натисни «📨 Подав»."+b.toCalendar(ctx, id), nil)
	case "m":
		if ok, err := move("interested", ""); err != nil {
			return "", err
		} else if !ok {
			return changed, edit("", nil)
		}
		if late {
			return "🤔 цікаво", edit("🤔 <b>Може</b>. Дедлайн уже минув, тому без нагадування", nil)
		}
		on := ""
		if was.Status == "interested" { // a second tap keeps the date he chose
			on = b.svc.PendingReminder(ctx, id)
		}
		if on == "" {
			if on, err = b.svc.Remind(ctx, id, ""); err != nil {
				return "", err
			}
		}
		return "🤔 нагадаю " + humanDate(on), edit("🤔 <b>Може</b> → нагадаю <b>"+humanDate(on)+"</b>"+b.toCalendar(ctx, id), nil)
	case "t":
		if late {
			return "Дедлайн уже минув", edit("", nil)
		}
		on, err := b.svc.Remind(ctx, id, "")
		if err != nil {
			return "", err
		}
		return "⏰ " + humanDate(on), edit("⏰ нагадаю <b>"+humanDate(on)+"</b> <i>(інша дата: <code>#"+parts[1]+" нагадай 10.12</code>)</i>", nil)
	case "n":
		var row1, row2 []telegram.Button
		for i, r := range skipReasons {
			btn := telegram.Button{Text: r.text, Data: fmt.Sprintf("r:%d:%s", id, r.key) + from.tag()}
			if i < 2 {
				row1 = append(row1, btn)
			} else {
				row2 = append(row2, btn)
			}
		}
		return "", edit("❌ <b>Ні</b> — чому? (1 тап, це навчає радар)", [][]telegram.Button{row1, row2,
			{button("↩️ Скасувати", fmt.Sprintf("c:%d", id)+from.tag())}})
	case "r":
		if len(parts) < 3 {
			return "", fmt.Errorf("невідома кнопка")
		}
		if parts[2] == "o" {
			return "", edit("✍️ Напиши причину: <code>#"+parts[1]+" пропуск: …</code>", nil)
		}
		reason := ""
		for _, r := range skipReasons {
			if r.key == parts[2] {
				reason = r.text
			}
		}
		if reason == "" {
			return "", fmt.Errorf("невідома причина")
		}
		if ok, err := move("skipped", reason); err != nil {
			return "", err
		} else if !ok {
			return changed, edit("", nil)
		}
		return "❌ пропуск", edit("❌ <b>Ні</b> — "+reason+b.fromCalendar(ctx, id), nil)
	}
	return "", fmt.Errorf("невідома кнопка")
}

// tgCard sends one card with its buttons (manual use and tests).
func tgCard(ctx context.Context, st *store.Store, id int64) error {
	b, err := newBot(st)
	if err != nil {
		return err
	}
	text, kb, err := b.cardScreen(ctx, id, place{}, "", nil)
	if err != nil {
		return err
	}
	_, err = b.tg.SendKB(ctx, b.chatID, text, kb, false)
	return err
}
