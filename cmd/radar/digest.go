package main

import (
	"context"
	"fmt"
	"html"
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
	if len(c.FitReasons) > 0 {
		line += "\n    <i>💡 " + html.EscapeString(clip(c.FitReasons[0], 90)) + "</i>"
	}
	return line
}

// buildDigest returns the digest text, its number buttons and the card ids in it.
func buildDigest(ctx context.Context, svc *opps.Service, now time.Time) (string, [][]telegram.Button, []int64, error) {
	focus, err := svc.InProgressFocus(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	mine := map[int64]bool{}
	all, err := svc.InProgress(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	for _, c := range all {
		mine[c.ID] = true
	}
	newTitle := "🔥 <b>Нове</b>"
	fresh, err := svc.Top(ctx, 5, 40, true)
	if err != nil {
		return "", nil, nil, err
	}
	if len(fresh) == 0 { // nothing new: show the best open ones instead
		newTitle = "🔥 <b>Під тебе</b> <i>(нового нема)</i>"
		top, err := svc.Top(ctx, 20, 50, false)
		if err != nil {
			return "", nil, nil, err
		}
		for _, c := range top {
			if !mine[c.ID] && len(fresh) < 5 {
				fresh = append(fresh, c)
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🔎 <b>Радар · %s %d %s</b>\n", weekdaysUA[now.Weekday()], now.Day(), monthsUA[now.Month()-1])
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
	section("💙 <b>У роботі</b>", focus.Cards)
	if focus.Hidden > 0 {
		fmt.Fprintf(&b, "\n<i>+ ще %d у роботі без термінових дедлайнів</i>\n", focus.Hidden)
	}
	if n == 0 {
		b.WriteString("\nСьогодні нічого нового.\n")
	}
	b.WriteString("\n<i>Тисни номер — відкрию картку.</i>")
	var kb [][]telegram.Button
	var row []telegram.Button
	for i, id := range ids {
		if i == digestMaxButtons {
			break
		}
		row = append(row, telegram.Button{Text: fmt.Sprintf("#%d", id), Data: fmt.Sprintf("o:%d", id)})
		if len(row) == 4 {
			kb, row = append(kb, row), nil
		}
	}
	row = append(row, telegram.Button{Text: "📋 Усі", Data: "all"})
	kb = append(kb, row)
	return strings.TrimSpace(b.String()), kb, ids, nil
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
	text, kb, _, err := buildDigest(ctx, b.svc, time.Now())
	if err != nil {
		return err
	}
	_, err = b.tg.SendKB(ctx, b.chatID, text, kb, false)
	return err
}
