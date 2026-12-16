package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"strings"
	"time"

	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/store"
	"github.com/ganfay/opportunity-radar/internal/telegram"
)

// Variant A: the code builds the digest (sections, dates, links, buttons);
// the AI only writes text: fit_reasons per card ("💡") and an optional free note.

const digestMaxButtons = 8

var weekdaysUA = [...]string{"нд", "пн", "вт", "ср", "чт", "пт", "сб"}

// dayDate: "2026-12-12" -> "12.12 (сб)". One date format everywhere.
func dayDate(d string) string {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return d
	}
	return t.Format("02.01") + " (" + weekdaysUA[t.Weekday()] + ")"
}

func digestLine(n int, c opps.Card) string {
	title := html.EscapeString(clip(c.Title, 60))
	if c.Link != "" {
		title = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(c.Link), title)
	}
	line := fmt.Sprintf("%d. <b>#%d</b> %s", n, c.ID, title)
	if c.Deadline != "" {
		dl := "до " + dayDate(c.Deadline)
		if c.DaysLeft != nil && *c.DaysLeft <= 3 {
			dl = "<b>" + dl + "</b> ⏰"
		}
		line += " — " + dl
	}
	if c.P >= 0 {
		line += fmt.Sprintf(" · <code>%.0f%%</code>", c.P*100)
	}
	if len(c.FitReasons) > 0 {
		line += "\n    <i>💡 " + html.EscapeString(clip(c.FitReasons[0], 90)) + "</i>"
	}
	return line
}

// digest is one built digest. Fresh = new cards (marked shown after sending).
type digest struct {
	Text   string
	KB     [][]telegram.Button
	Fresh  []int64
	Urgent int // in-progress cards with a deadline today or tomorrow
}

// buildDigest builds the digest. evening = short: only new cards and deadlines <= 1 day,
// no "best open" fallback.
func buildDigest(ctx context.Context, svc *opps.Service, now time.Time, evening bool) (digest, error) {
	var d digest
	focus, err := svc.InProgressFocus(ctx)
	if err != nil {
		return d, err
	}
	all, err := svc.InProgress(ctx)
	if err != nil {
		return d, err
	}
	mine := map[int64]bool{}
	for _, c := range all {
		mine[c.ID] = true
	}
	newTitle := "🔥 <b>Нове</b>"
	run, err := svc.LatestMLRun(ctx)
	if err != nil {
		return d, err
	}
	pol := opps.PolicyOf(run)
	var fresh, explore []opps.Card
	var pick opps.ModelPick
	if run != nil { // the filter chooses (model or rule, see opps.Policy)
		if pick, err = svc.PickFresh(ctx, pol, nil); err != nil {
			return d, err
		}
		fresh, explore = pick.Show, pick.Explore
	} else if fresh, err = svc.Top(ctx, 5, 40, true); err != nil {
		return d, err
	}
	for _, c := range append(append([]opps.Card{}, fresh...), explore...) {
		d.Fresh = append(d.Fresh, c.ID)
	}
	var top []opps.Card
	if len(fresh) == 0 && !evening { // nothing new: show the best open ones instead
		newTitle = "🔥 <b>Під тебе</b> <i>(нового нема)</i>"
		if top, err = svc.Top(ctx, 20, 50, false); err != nil {
			return d, err
		}
		for _, c := range top {
			if !mine[c.ID] && len(fresh) < 5 {
				fresh = append(fresh, c)
			}
		}
	}
	work := focus.Cards
	if evening {
		work = nil
		for _, c := range focus.Cards {
			if c.DaysLeft != nil && *c.DaysLeft <= 1 {
				work = append(work, c)
			}
		}
	}
	for _, c := range work {
		if c.DaysLeft != nil && *c.DaysLeft <= 1 {
			d.Urgent++
		}
	}
	var b strings.Builder
	icon := "🔎"
	if evening {
		icon = "🌙"
	}
	fmt.Fprintf(&b, "%s <b>Радар · %s %d %s</b>\n", icon, weekdaysUA[now.Weekday()], now.Day(), monthsUA[now.Month()-1])
	var ids []int64
	n := 0
	section := func(title string, cs []opps.Card) {
		if len(cs) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s (%d)\n", title, len(cs))
		for _, c := range cs {
			n++
			b.WriteString(digestLine(n, c) + "\n")
			ids = append(ids, c.ID)
		}
	}
	section(newTitle, fresh)
	section("💙 <b>У роботі</b>", work)
	if focus.Hidden > 0 && !evening {
		fmt.Fprintf(&b, "\n<i>+ ще %d у роботі без термінових дедлайнів</i>\n", focus.Hidden)
	}
	section("🎲 <b>Перевірка</b> <i>(фільтр це сховав би. Треба було показати? 👍/👎 нижче)</i>", explore)
	var review []opps.Card
	if run != nil && now.Weekday() == time.Monday && !evening {
		exclude := append([]int64{}, d.Fresh...)
		if review, err = svc.HiddenForReview(ctx, pol, 7, 5, exclude); err != nil {
			return d, err
		}
		for _, c := range review {
			d.Fresh = append(d.Fresh, c.ID)
		}
	}
	section("🙈 <b>Сховані за тиждень — точно?</b> <i>(найближчі до порогу, 👍/👎 нижче)</i>", review)
	if run != nil && (pick.Hidden > 0 || pick.Waiting > 0) {
		who := "правило fit&lt;15" // HTML: a bare "<" makes Telegram reject the whole digest
		if pol.UseModel {
			who = "модель"
		}
		fmt.Fprintf(&b, "\n<i>🧠 %s сховало %d, ще %d чекають наступного дайджесту · /ml</i>\n", who, pick.Hidden, pick.Waiting)
	}
	if n == 0 {
		b.WriteString("\nСьогодні нічого нового.\n")
	}
	if now.Weekday() == time.Monday && !evening {
		if s, err := svc.Stats(ctx, 7); err == nil {
			fmt.Fprintf(&b, "\n📊 Тиждень: знайдено %d → карток %d → показано %d → цікаво %d → подав %d\n",
				s.RawNew, s.Cards, s.Shown, s.Interested, s.Applied)
		}
	}
	b.WriteString("\n<i>Тисни номер — відкрию картку.</i>")
	var row []telegram.Button
	for i, id := range ids {
		if i == digestMaxButtons {
			break
		}
		row = append(row, telegram.Button{Text: fmt.Sprintf("#%d", id), Data: fmt.Sprintf("o:%d", id)})
		if len(row) == 4 {
			d.KB, row = append(d.KB, row), nil
		}
	}
	row = append(row, telegram.Button{Text: "📋 Усі", Data: "all"})
	d.KB = append(d.KB, row)
	check := func(cs []opps.Card, tag string) { // tag: "" = 🎲 (random), ":r" = weekly review (closest calls)
		for _, c := range cs {
			d.KB = append(d.KB, []telegram.Button{
				{Text: fmt.Sprintf("#%d 👍 треба", c.ID), Data: fmt.Sprintf("x:%d:1%s", c.ID, tag)},
				{Text: fmt.Sprintf("#%d 👎 ні", c.ID), Data: fmt.Sprintf("x:%d:0%s", c.ID, tag)},
			})
		}
	}
	check(explore, "")
	check(review, ":r")
	d.Text = strings.TrimSpace(b.String())
	return d, nil
}

// digestSend is the daily step after collect + normalize: the code builds and sends
// the digest; note (written by the AI, may be empty) goes first as a separate message.
// After a successful send the new cards are marked shown and the slot is closed.
func digestSend(ctx context.Context, st *store.Store, note, noteFile string) error {
	b, err := newBot(st)
	if err != nil {
		return err
	}
	status, err := b.svc.DigestStatus(ctx)
	if err != nil {
		return err
	}
	if !status.Due {
		fmt.Println("digest: not due (" + status.SlotKey + ")")
		return nil
	}
	evening := status.Slot == "evening"
	scoreBeforeDigest(ctx, st)
	d, err := buildDigest(ctx, b.svc, time.Now(), evening)
	if err != nil {
		return err
	}
	note = strings.TrimSpace(note)
	if evening && len(d.Fresh) == 0 && d.Urgent == 0 && note == "" {
		fmt.Println("digest: evening, nothing new: not sent")
		_, err := b.svc.DigestSent(ctx)
		return err
	}
	if note != "" { // AI text comes from untrusted posts: no links or other tags, only <b>, <i>, <blockquote>
		if err := b.tg.Send(ctx, b.chatID, "🤖 "+safeNote(note), 0, true); err != nil {
			// broken HTML from the AI must not block the digest: send it as plain text
			if err := b.tg.Send(ctx, b.chatID, "🤖 "+html.EscapeString(note), 0, true); err != nil {
				return err
			}
		}
		if noteFile != "" { // delivered: a retry after a failed digest must not send it again
			_ = os.Remove(noteFile)
		}
	}
	if _, err := b.tg.SendKB(ctx, b.chatID, d.Text, d.KB, false); err != nil {
		return err
	}
	// Sent: close the slot even if marking fails, or the next run would send it all again.
	var markErr error
	if len(d.Fresh) > 0 {
		_, markErr = b.svc.MarkShown(ctx, d.Fresh)
	}
	if _, err := b.svc.DigestSent(ctx); err != nil {
		return errors.Join(err, markErr)
	}
	if markErr != nil {
		fmt.Fprintln(os.Stderr, "digest: mark shown:", markErr)
	}
	if !evening && time.Now().Weekday() == time.Monday {
		b.sendMLChart(ctx, st) // weekly: is the model getting better?
	}
	if noteFile != "" { // a note is sent once: a failed AI run must not repeat an old one
		_ = os.Remove(noteFile)
	}
	fmt.Printf("digest: sent (%s), %d new cards\n", status.SlotKey, len(d.Fresh))
	return nil
}

// noteTags: the only tags the AI note keeps (plain, no attributes: no links).
var noteTags = strings.NewReplacer(
	"&lt;b&gt;", "<b>", "&lt;/b&gt;", "</b>", "&lt;i&gt;", "<i>", "&lt;/i&gt;", "</i>",
	"&lt;blockquote&gt;", "<blockquote>", "&lt;/blockquote&gt;", "</blockquote>")

// safeNote escapes the AI note, then restores the few harmless tags. A link in it
// could come from a post (prompt injection) and look like the bot's own advice.
func safeNote(note string) string {
	return noteTags.Replace(html.EscapeString(note))
}

// digestShow prints the digest that would go out now, with its buttons. Nothing is sent or marked.
func digestShow(ctx context.Context, st *store.Store, evening bool) error {
	svc, err := newService(st)
	if err != nil {
		return err
	}
	scoreBeforeDigest(ctx, st)
	d, err := buildDigest(ctx, svc, time.Now(), evening)
	if err != nil {
		return err
	}
	fmt.Println(d.Text)
	for _, row := range d.KB {
		var bs []string
		for _, btn := range row {
			bs = append(bs, "["+btn.Text+"]")
		}
		fmt.Println(strings.Join(bs, " "))
	}
	return nil
}

// tgPreview sends the A-variant test: message 1 = the AI part (free note),
// message 2 = the part built by code, with buttons. Cards are not marked as shown.
func tgPreview(ctx context.Context, st *store.Store, aiNote string) error {
	b, err := newBot(st)
	if err != nil {
		return err
	}
	if aiNote != "" {
		if err := b.tg.Send(ctx, b.chatID, "🤖 <b>Від ШІ</b>\n"+html.EscapeString(aiNote), 0, false); err != nil {
			return err
		}
	}
	d, err := buildDigest(ctx, b.svc, time.Now(), false)
	if err != nil {
		return err
	}
	_, err = b.tg.SendKB(ctx, b.chatID, d.Text, d.KB, false)
	return err
}
