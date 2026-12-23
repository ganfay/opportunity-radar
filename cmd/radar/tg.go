package main

import (
	"context"
	"fmt"
	"html"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ganfay/opportunity-radar/internal/google"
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

// reminderHours: reminders go out only in this local time window.
const reminderFrom, reminderTo = 9, 22

const tgHelp = `<b>Як відповідати</b> (кожен рядок окремо, можна кілька в одному повідомленні):
#22 цікаво
#9 подаю (або зареєструюсь) / #9 подав (або зареєструвався, їду)
#24 пізніше  <i>(покажу знову в наступному дайджесті)</i>
#29 нагадай  <i>(за 3 дні до дедлайну, для далеких — за 7 або 30; або: нагадай 10.12 / завтра / через 2 тижні)</i>
#19 вік ок  <i>(обмеження за віком мене не стосується)</i>
#7 пропуск: треба 3 курс  <i>(причина обов'язкова)</i>
#30 прийняли / #30 відмова
#3 #23 пропуск: дубль
#22 це онлайн?  <i>(будь-який текст про картку — відгук)</i>
Просто текст без #id — загальний відгук, ШІ врахує його в наступних оцінках.

/menu — меню: нове, мої, дедлайни
/label — розмітка для ML: 👍 / 👎 по одній картці (навчає радар)
/ml — якість моделі: recall, precision, accuracy і як вони змінюються
/top — найкращі відкриті картки
/stats — метрики за 30 днів`

// bot is the Telegram side of the radar. Only messages from TG_CHAT_ID are
// accepted: the bot is public, anyone can write to it.
type bot struct {
	st     *store.Store
	svc    *opps.Service
	tg     *telegram.Client
	chatID int64
	gcal   *google.Client // nil = KSE account not connected: no calendar
}

func newBot(st *store.Store) (*bot, error) {
	sec, err := secrets.Load(secrets.DefaultPath())
	if err != nil {
		return nil, err
	}
	tok, err := sec.Get("TG_BOT_TOKEN")
	if err != nil {
		return nil, err
	}
	chatSecret, err := sec.Get("TG_CHAT_ID")
	if err != nil {
		return nil, err
	}
	chatID, err := strconv.ParseInt(chatSecret.Value(), 10, 64)
	if err != nil || chatID <= 0 {
		// private chat only: its id is the owner's user id. A group id would let every member steer the bot.
		return nil, fmt.Errorf("TG_CHAT_ID must be your private chat id (a positive number)")
	}
	svc, err := newService(st)
	if err != nil {
		return nil, err
	}
	b := &bot{st: st, svc: svc, tg: telegram.New(tok), chatID: chatID}
	if u := os.Getenv("RADAR_TG_API"); u != "" { // a local Bot API server, or a fake one for tests
		b.tg.BaseURL = strings.TrimRight(u, "/")
	}
	if g, err := google.New(filepath.Dir(secrets.DefaultPath())); err == nil && g.LoggedIn() {
		b.gcal = g
	}
	return b, nil
}

func (b *bot) offset(ctx context.Context) (int64, error) {
	last, err := b.st.GetKV(ctx, "tg_offset")
	if err != nil {
		return 0, err
	}
	n, _ := strconv.ParseInt(last, 10, 64)
	return n, nil
}

// mine: a text message from the owner, in the owner's private chat
// (in a private chat the chat id is the user id).
func (b *bot) mine(m *telegram.Message) bool {
	return m != nil && m.Text != "" && m.Chat.ID == b.chatID && m.From != nil && m.From.ID == b.chatID
}

// reply handles one message. ok = false when it was not from the owner's chat.
func (b *bot) reply(ctx context.Context, m *telegram.Message, quote bool) (text string, applied, ok bool) {
	if !b.mine(m) {
		return "", false, false
	}
	parsed := telegram.Parse(m.Text)
	text, applied = handleMessage(ctx, b.svc, parsed)
	if quote && parsed.Command == "" { // quote what this answer is about
		text = "<blockquote>" + html.EscapeString(clip(m.Text, 300)) + "</blockquote>\n" + text
	}
	if applied {
		if s, err := b.svc.Stats(ctx, 30); err == nil {
			text += fmt.Sprintf("\n🚀 Заявок цього місяця: <b>%d</b>", s.AppliedThisMonth)
		}
	}
	return text, applied, true
}

// tgSync is the one-shot mode (cron/timer): read what came since the last run,
// answer in one silent message, send due reminders.
func tgSync(ctx context.Context, st *store.Store) error {
	b, err := newBot(st)
	if err != nil {
		return err
	}
	offset, err := b.offset(ctx)
	if err != nil {
		return err
	}
	ups, err := b.tg.Updates(ctx, offset+1, 0)
	if err != nil {
		return err
	}
	handled, ignored := 0, 0
	var replies []string
	for _, u := range ups {
		if u.Callback != nil { // a button tap: handle it here too, or it is lost with the offset
			b.callback(ctx, u.Callback)
			handled++
		}
		if u.Message != nil && u.Message.Text != "" {
			if b.mine(u.Message) && isMenuCmd(u.Message) {
				if err := b.menuSend(ctx); err != nil {
					fmt.Fprintln(os.Stderr, "tg: menu:", err)
					replies = append(replies, "⚠️ Меню не відкрилось, спробуй /menu ще раз.")
				}
				handled++
			} else if b.mine(u.Message) && isLabelCmd(u.Message) {
				if err := b.labelSend(ctx); err != nil {
					fmt.Fprintln(os.Stderr, "tg: label:", err)
				}
				handled++
			} else if text, _, ok := b.reply(ctx, u.Message, true); ok {
				replies = append(replies, text)
				handled++
			} else {
				ignored++
			}
		}
		// Saved after each update: a crash never applies the same message twice.
		if err := st.SetKV(ctx, "tg_offset", strconv.FormatInt(u.UpdateID, 10)); err != nil {
			return err
		}
	}
	if len(replies) > 0 {
		if err := b.tg.Send(ctx, b.chatID, strings.Join(replies, "\n\n"), 0, true); err != nil {
			fmt.Fprintln(os.Stderr, "tg: reply failed:", err)
		}
	}
	if len(ups) > 0 {
		fmt.Printf("tg: %d messages handled, %d from other chats ignored\n", handled, ignored)
	}
	return b.sendReminders(ctx)
}

// tgServe is the always-on mode (systemd service): long polling, so every
// message is answered within seconds, and reminders are checked every few minutes.
// Only one getUpdates reader may run: do not keep the old radar-tg-sync timer on.
func tgServe(ctx context.Context, st *store.Store) error {
	b, err := newBot(st)
	if err != nil {
		return err
	}
	offset, err := b.offset(ctx)
	if err != nil {
		return err
	}
	quick, cancel := context.WithTimeout(ctx, 5*time.Second)
	if err := b.tg.SetCommands(quick, menuCommands); err != nil { // the "/" list; the bot works without it
		fmt.Fprintln(os.Stderr, "tg: commands:", err)
	}
	cancel()
	fmt.Println("tg serve: listening")
	backoff := 5 * time.Second
	var lastReminders time.Time
	for ctx.Err() == nil {
		if time.Since(lastReminders) >= 5*time.Minute {
			if err := b.sendReminders(ctx); err != nil {
				fmt.Fprintln(os.Stderr, "tg: reminders:", err)
			}
			lastReminders = time.Now()
		}
		ups, err := b.tg.Updates(ctx, offset+1, telegram.PollTimeout)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			// Laptop asleep, no network, Telegram 5xx: wait and try again, never crash-loop.
			fmt.Fprintf(os.Stderr, "tg: %v (retry in %s)\n", err, backoff)
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 5*time.Minute)
			continue
		}
		backoff = 5 * time.Second
		for _, u := range ups {
			if u.Callback != nil {
				b.callback(ctx, u.Callback)
			} else if b.mine(u.Message) && (isLabelCmd(u.Message) || isMenuCmd(u.Message)) {
				send := b.menuSend
				if isLabelCmd(u.Message) {
					send = b.labelSend
				}
				if err := send(ctx); err != nil {
					fmt.Fprintln(os.Stderr, "tg:", err)
					_ = b.tg.Send(ctx, b.chatID, "⚠️ "+html.EscapeString(shortErr(err)), u.Message.MessageID, true)
				}
			} else if text, _, ok := b.reply(ctx, u.Message, false); ok {
				if err := b.tg.Send(ctx, b.chatID, text, u.Message.MessageID, true); err != nil {
					fmt.Fprintln(os.Stderr, "tg: reply failed:", err)
				}
			}
			offset = u.UpdateID
			if err := st.SetKV(ctx, "tg_offset", strconv.FormatInt(offset, 10)); err != nil {
				return err
			}
		}
	}
	fmt.Println("tg serve: stopped")
	return nil
}

// sendReminders sends due reminders in one loud message (inside reminderHours).
// A reminder is closed only after Telegram accepted the message.
func (b *bot) sendReminders(ctx context.Context) error {
	if h := time.Now().Hour(); h < reminderFrom || h >= reminderTo {
		return nil
	}
	due, err := b.svc.DueReminders(ctx)
	if err != nil || len(due) == 0 {
		return err
	}
	var sb strings.Builder
	sb.WriteString("⏰ <b>Нагадування</b>\n")
	var kb [][]telegram.Button // a tap opens the card in the working message
	for i, d := range due {
		c := d.Card
		if i < digestMaxButtons {
			if i%4 == 0 {
				kb = append(kb, nil)
			}
			kb[len(kb)-1] = append(kb[len(kb)-1], button(fmt.Sprintf("#%d", c.ID), fmt.Sprintf("o:%d", c.ID)))
		}
		sb.WriteString("\n" + cardLine(c))
		if c.DaysLeft != nil {
			switch left := *c.DaysLeft; {
			case left == 0:
				sb.WriteString(" — <b>дедлайн сьогодні</b>")
			case left > 3:
				fmt.Fprintf(&sb, " (%d дн.)", left)
			}
		}
		fmt.Fprintf(&sb, "\n<code>#%d подав</code> · <code>#%d нагадай завтра</code> · <code>#%d пропуск: …</code>\n", c.ID, c.ID, c.ID)
	}
	if _, err := b.tg.SendKB(ctx, b.chatID, strings.TrimSpace(sb.String()), kb, false); err != nil {
		return err
	}
	for _, d := range due {
		if err := b.svc.MarkReminderSent(ctx, d.ReminderID); err != nil {
			return err
		}
	}
	fmt.Printf("tg: %d reminders sent\n", len(due))
	return nil
}

func handleMessage(ctx context.Context, svc *opps.Service, p telegram.Parsed) (string, bool) {
	var out []string
	switch p.Command {
	case "/top":
		return tgTop(ctx, svc), false
	case "/stats":
		return tgStats(ctx, svc), false
	case "/ml":
		return tgML(ctx, svc), false
	case "/help":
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
			switch a.Status {
			case "later":
				err = svc.Later(ctx, id)
			case "remind":
				var on string
				if on, err = svc.Remind(ctx, id, a.Reason); err == nil {
					out = append(out, fmt.Sprintf("⏰ %s → нагадаю %s", cardRef(ctx, svc, id), humanDate(on)))
					continue
				}
			case "age_ok":
				var restored bool
				if restored, err = svc.AgeOK(ctx, id); err == nil {
					msg := "вік більше не знижує оцінку"
					if !restored {
						msg += ", ШІ перерахує картку в наступному дайджесті"
					}
					out = append(out, fmt.Sprintf("✅ %s → %s", cardRef(ctx, svc, id), msg))
					continue
				}
			default:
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
			line := fmt.Sprintf("📝 %s: відгук записав", cardRef(ctx, svc, n.OpportunityID))
			if on := svc.PendingReminder(ctx, n.OpportunityID); on == "" {
				line += fmt.Sprintf(" (подався? <code>#%d подав</code> · нагадати: <code>#%d нагадай</code>)", n.OpportunityID, n.OpportunityID)
			}
			out = append(out, line)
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

var monthsUA = [...]string{"січ", "лют", "бер", "квіт", "трав", "черв", "лип", "серп", "вер", "жовт", "лист", "груд"}

// humanDate: "2026-12-09" -> "9 груд (чт)", "сьогодні" or "завтра", so a reminder date is never misread.
func humanDate(d string) string {
	t, err := time.ParseInLocation("2006-01-02", d, time.Local)
	if err != nil {
		return d
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	// whole calendar days (rounded: a DST day is 23 or 25 hours long)
	switch int(math.Round(t.Sub(today).Hours() / 24)) {
	case 0:
		return "сьогодні"
	case 1:
		return "завтра"
	}
	days := [...]string{"нд", "пн", "вт", "ср", "чт", "пт", "сб"}
	return fmt.Sprintf("%d %s (%s)", t.Day(), monthsUA[t.Month()-1], days[t.Weekday()])
}
