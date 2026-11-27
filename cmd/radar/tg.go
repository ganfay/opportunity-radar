package main

import (
	"context"
	"fmt"
	"html"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/secrets"
	"github.com/ganfay/opportunity-radar/internal/store"
	"github.com/ganfay/opportunity-radar/internal/telegram"
)

var statusUA = map[string]string{
	"new": "нове", "seen": "бачив", "interested": "цікаво", "skipped": "пропуск",
	"applying": "подаюсь", "applied": "подав", "accepted": "прийняли", "rejected": "відмова",
	"later": "покажу ще раз у наступному дайджесті",
}

const tgHelp = `<b>Як відповідати</b> (кожен рядок окремо, можна кілька в одному повідомленні):
#22 цікаво
#9 подаю / #9 подав (або зареєструвався)
#24 пізніше  <i>(покажу знову в наступному дайджесті)</i>
#7 пропуск: треба 3 курс  <i>(причина обов'язкова)</i>
#30 прийняли / #30 відмова
#3 #23 пропуск: дубль
#22 це онлайн?  <i>(будь-який текст про картку — відгук)</i>
Просто текст без #id — загальний відгук, ШІ врахує його в наступних оцінках.

/top — найкращі відкриті картки
/stats — метрики за 30 днів`

// tgSync reads new messages from the bot, applies statuses/feedback and replies.
// Only messages from TG_CHAT_ID are accepted: the bot is public, anyone can write to it.
func tgSync(ctx context.Context, st *store.Store) error {
	sec, err := secrets.Load(secrets.DefaultPath())
	if err != nil {
		return err
	}
	tok, err := sec.Get("TG_BOT_TOKEN")
	if err != nil {
		return err
	}
	chatSecret, err := sec.Get("TG_CHAT_ID")
	if err != nil {
		return err
	}
	chatID, err := strconv.ParseInt(chatSecret.Value(), 10, 64)
	if err != nil {
		return fmt.Errorf("TG_CHAT_ID must be a number")
	}
	svc, err := newService(st)
	if err != nil {
		return err
	}
	tg := telegram.New(tok)

	last, err := st.GetKV(ctx, "tg_offset")
	if err != nil {
		return err
	}
	offset, _ := strconv.ParseInt(last, 10, 64)
	ups, err := tg.Updates(ctx, offset+1)
	if err != nil {
		return err
	}
	handled, ignored := 0, 0
	var replies []string
	applied := false
	for _, u := range ups {
		if m := u.Message; m != nil && m.Text != "" {
			if m.Chat.ID != chatID {
				ignored++
			} else {
				parsed := telegram.Parse(m.Text)
				reply, a := handleMessage(ctx, svc, parsed)
				if parsed.Command == "" { // quote what this answer is about
					reply = "<blockquote>" + html.EscapeString(clip(m.Text, 300)) + "</blockquote>\n" + reply
				}
				replies = append(replies, reply)
				applied = applied || a
				handled++
			}
		}
		// Saved after each update: a crash never applies the same message twice.
		if err := st.SetKV(ctx, "tg_offset", strconv.FormatInt(u.UpdateID, 10)); err != nil {
			return err
		}
	}
	// One silent message per sync, not one loud reply per message.
	if len(replies) > 0 {
		if applied {
			if s, err := svc.Stats(ctx, 30); err == nil {
				replies = append(replies, fmt.Sprintf("🚀 Заявок цього місяця: <b>%d</b>", s.AppliedThisMonth))
			}
		}
		if err := tg.Send(ctx, chatID, strings.Join(replies, "\n\n"), 0, true); err != nil {
			fmt.Fprintln(os.Stderr, "tg: reply failed:", err)
		}
	}
	if len(ups) > 0 {
		fmt.Printf("tg: %d messages handled, %d from other chats ignored\n", handled, ignored)
	}
	return nil
}

func handleMessage(ctx context.Context, svc *opps.Service, p telegram.Parsed) (string, bool) {
	var out []string
	switch p.Command {
	case "/top":
		return tgTop(ctx, svc), false
	case "/stats":
		return tgStats(ctx, svc), false
	case "/start", "/help":
		return tgHelp, false
	case "":
	default:
		out = append(out, "Не знаю команду "+html.EscapeString(p.Command)+".")
	}
	appliedNow := false
	for _, a := range p.Actions {
		for _, id := range a.IDs {
			if a.Status == "skipped" && a.Reason == "" {
				out = append(out, fmt.Sprintf("⚠️ #%d: напиши причину — <code>#%d пропуск: чому</code> (це навчає радар)", id, id))
				continue
			}
			var err error
			if a.Status == "later" {
				err = svc.Later(ctx, id)
			} else {
				err = svc.SetStatus(ctx, id, a.Status, a.Reason)
			}
			if err != nil {
				out = append(out, fmt.Sprintf("⚠️ #%d: %s", id, html.EscapeString(shortErr(err))))
				continue
			}
			line := fmt.Sprintf("✅ %s → %s", cardRef(ctx, svc, id), statusUA[a.Status])
			if a.Reason != "" {
				line += " (" + html.EscapeString(a.Reason) + ")"
			}
			out = append(out, line)
			appliedNow = appliedNow || a.Status == "applied"
		}
	}
	for _, n := range p.Notes {
		kind := "note"
		if _, err := svc.AddFeedback(ctx, n.OpportunityID, kind, n.Text); err != nil {
			out = append(out, "⚠️ відгук не записано: "+html.EscapeString(shortErr(err)))
			continue
		}
		if n.OpportunityID != 0 {
			out = append(out, fmt.Sprintf("📝 %s: відгук записав (подався? <code>#%d подав</code> · нагадати: <code>#%d пізніше</code>)",
				cardRef(ctx, svc, n.OpportunityID), n.OpportunityID, n.OpportunityID))
		} else {
			out = append(out, "📝 Відгук записав, врахую в наступному дайджесті.")
		}
	}
	if len(out) == 0 {
		return tgHelp, false
	}
	return strings.Join(out, "\n"), appliedNow
}

// cardRef: "<b>#22</b> Зустріч «Чому AI-агенти…»", so the reply says which card it was.
func cardRef(ctx context.Context, svc *opps.Service, id int64) string {
	ref := fmt.Sprintf("<b>#%d</b>", id)
	if t := svc.Title(ctx, id); t != "" {
		ref += " " + html.EscapeString(clip(t, 50))
	}
	return ref
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func shortErr(err error) string {
	s := strings.TrimPrefix(err.Error(), "invalid input, fix and call again:\n- ")
	return strings.ReplaceAll(s, "\n- ", "; ")
}

func tgTop(ctx context.Context, svc *opps.Service) string {
	mine, err := svc.InProgress(ctx)
	if err != nil {
		return "⚠️ " + html.EscapeString(err.Error())
	}
	all, err := svc.Top(ctx, 40, 0, false)
	if err != nil {
		return "⚠️ " + html.EscapeString(err.Error())
	}
	inMine := map[int64]bool{}
	for _, c := range mine {
		inMine[c.ID] = true
	}
	var hot, maybe []opps.Card
	weak := 0
	for _, c := range all {
		switch {
		case inMine[c.ID]:
		case c.FitScore >= 50:
			hot = append(hot, c)
		case c.FitScore >= 20:
			maybe = append(maybe, c)
		default:
			weak++
		}
	}
	var b strings.Builder
	section := func(title string, cs []opps.Card) {
		if len(cs) == 0 {
			return
		}
		b.WriteString("\n" + title + "\n")
		for _, c := range cs {
			b.WriteString(cardLine(c) + "\n")
		}
	}
	section("💙 <b>В роботі</b>", mine)
	section("🔥 <b>Під тебе</b>", hot)
	section("👀 <b>Теж глянь</b>", maybe)
	if weak > 0 {
		fmt.Fprintf(&b, "\n<i>+ ще %d слабких</i>", weak)
	}
	if b.Len() == 0 {
		return "Відкритих карток нема."
	}
	return strings.TrimSpace(b.String())
}

// cardLine: "#9 Title (link) · до 27.11 (1 дн.)" — the title is the link, no "link" words.
func cardLine(c opps.Card) string {
	title := c.Title
	if r := []rune(title); len(r) > 60 {
		title = string(r[:57]) + "…"
	}
	title = html.EscapeString(title)
	if c.Link != "" {
		title = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(c.Link), title)
	}
	line := fmt.Sprintf("<b>#%d</b> %s", c.ID, title)
	if c.Deadline != "" {
		if t, err := time.Parse("2006-01-02", c.Deadline); err == nil {
			line += " · до " + t.Format("02.01")
			if *c.DaysLeft <= 3 {
				line += fmt.Sprintf(" ⏰%d дн.", *c.DaysLeft)
			}
		}
	}
	if c.Status == "applying" {
		line += " · подаюсь"
	}
	return line
}

func tgStats(ctx context.Context, svc *opps.Service) string {
	s, err := svc.Stats(ctx, 30)
	if err != nil {
		return "⚠️ " + html.EscapeString(err.Error())
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📊 <b>Радар за 30 днів</b>\n★ Заявок цього місяця: <b>%d</b>\n\n", s.AppliedThisMonth)
	fmt.Fprintf(&b, "Знайдено %d → карток %d → показано %d → цікаво %d → подаюсь %d → подав %d → прийняли %d\n",
		s.RawNew, s.Cards, s.Shown, s.Interested, s.Applying, s.Applied, s.Accepted)
	fmt.Fprintf(&b, "Пропущено тобою: %d, відгуків: %d\n\n", s.SkippedByYou, len(s.Feedback))
	for _, x := range s.Sources {
		last := x.LastOK
		if t, err := time.Parse(time.RFC3339, last); err == nil {
			last = t.Local().Format("02.01 15:04")
		}
		fmt.Fprintf(&b, "%s: %d/%d ок, останній ок %s\n", x.Source, x.OKRuns, x.Runs, last)
	}
	fmt.Fprintf(&b, "Черга ШІ: %d, помилок ШІ: %d", s.Backlog, s.ToolErrors)
	return b.String()
}
