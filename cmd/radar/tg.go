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
	for _, u := range ups {
		if m := u.Message; m != nil && m.Text != "" {
			if m.Chat.ID != chatID {
				ignored++
			} else {
				reply := handleMessage(ctx, svc, telegram.Parse(m.Text))
				if err := tg.Send(ctx, chatID, reply, m.MessageID); err != nil {
					fmt.Fprintln(os.Stderr, "tg: reply failed:", err)
				}
				handled++
			}
		}
		// Saved after each update: a crash never applies the same message twice.
		if err := st.SetKV(ctx, "tg_offset", strconv.FormatInt(u.UpdateID, 10)); err != nil {
			return err
		}
	}
	if len(ups) > 0 {
		fmt.Printf("tg: %d messages handled, %d from other chats ignored\n", handled, ignored)
	}
	return nil
}

func handleMessage(ctx context.Context, svc *opps.Service, p telegram.Parsed) string {
	var out []string
	switch p.Command {
	case "/top":
		return tgTop(ctx, svc)
	case "/stats":
		return tgStats(ctx, svc)
	case "/start", "/help":
		return tgHelp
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
			line := fmt.Sprintf("✅ #%d → %s", id, statusUA[a.Status])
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
			out = append(out, fmt.Sprintf("📝 #%d: записав відгук. Якщо вже подався — <code>#%d подав</code>, нагадати — <code>#%d пізніше</code>",
				n.OpportunityID, n.OpportunityID, n.OpportunityID))
		} else {
			out = append(out, "📝 Записав відгук — ШІ врахує його в наступному дайджесті.")
		}
	}
	if len(out) == 0 {
		return tgHelp
	}
	if appliedNow {
		if s, err := svc.Stats(ctx, 30); err == nil {
			out = append(out, fmt.Sprintf("🚀 Заявок цього місяця: <b>%d</b>", s.AppliedThisMonth))
		}
	}
	return strings.Join(out, "\n")
}

func shortErr(err error) string {
	s := strings.TrimPrefix(err.Error(), "invalid input, fix and call again:\n- ")
	return strings.ReplaceAll(s, "\n- ", "; ")
}

func tgTop(ctx context.Context, svc *opps.Service) string {
	cs, err := svc.Top(ctx, 15, 0, false)
	if err != nil {
		return "⚠️ " + html.EscapeString(err.Error())
	}
	if len(cs) == 0 {
		return "Відкритих карток нема."
	}
	var b strings.Builder
	b.WriteString("🎯 <b>Відкриті картки</b>\n")
	for _, c := range cs {
		fmt.Fprintf(&b, "\n<b>#%d</b> [%d] %s", c.ID, c.FitScore, html.EscapeString(c.Title))
		if c.Deadline != "" {
			fmt.Fprintf(&b, " — ⏰%s (%d дн.)", c.Deadline, *c.DaysLeft)
		}
		if c.Status != "new" {
			b.WriteString(" · " + statusUA[c.Status])
		}
		if c.Link != "" {
			fmt.Fprintf(&b, ` — <a href="%s">link</a>`, html.EscapeString(c.Link))
		}
	}
	return b.String()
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
