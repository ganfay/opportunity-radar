package opps

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Reminders are decided and sent by code, not by the AI digest: "#29 нагадай"
// must work even when the daily automation is down.

// RemindLead is how many days before the deadline "#id нагадай" fires when the
// deadline is `left` days away: a far deadline needs time to prepare, and a card for
// next summer must not come back every few days.
func RemindLead(left int) int {
	switch {
	case left > 60:
		return 30
	case left >= 14:
		return 7
	}
	return 3
}

// RemindNoDeadline is the delay for cards without a deadline.
const RemindNoDeadline = 3

var (
	reDayMonth = regexp.MustCompile(`\b(\d{1,2})\.(\d{1,2})\b`)
	reInDays   = regexp.MustCompile(`(?:через\s+)?(\d{1,2})\s*(?:дн|день|дні|днів|d\b)`)
	reInMonth  = regexp.MustCompile(`через\s+місяць`)
	reInWeeks  = regexp.MustCompile(`(?:через\s+)?(\d{1,2})?\s*(?:тижн|тиждень|тижд|w\b)`)
)

// RemindDate picks the local date for a reminder. hint is what the student wrote
// after "нагадай": "10.12", "завтра", "через 2 дні", "через 2 тижні" / "через тиждень",
// "через місяць", or anything else (default rule).
// Default: RemindLead days before the deadline (never in the past), or in
// RemindNoDeadline days when there is no deadline.
func RemindDate(today time.Time, deadline, hint string) string {
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	tomorrow := today.AddDate(0, 0, 1)
	h := strings.ToLower(hint)
	switch {
	case strings.Contains(h, "післязавтра"):
		return today.AddDate(0, 0, 2).Format(dateLayout)
	case strings.Contains(h, "завтра"):
		return tomorrow.Format(dateLayout)
	case strings.Contains(h, "сьогодні"):
		return today.Format(dateLayout)
	}
	if m := reDayMonth.FindStringSubmatch(h); m != nil {
		d, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		if d >= 1 && d <= 31 && mo >= 1 && mo <= 12 {
			t := time.Date(today.Year(), time.Month(mo), d, 0, 0, 0, 0, time.UTC)
			if t.Before(today) { // "05.01" written in December = next January
				t = t.AddDate(1, 0, 0)
			}
			return t.Format(dateLayout)
		}
	}
	if m := reInDays.FindStringSubmatch(h); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n >= 1 && n <= 60 {
			return today.AddDate(0, 0, n).Format(dateLayout)
		}
	}
	if m := reInWeeks.FindStringSubmatch(h); m != nil {
		n := 1 // "через тиждень" = one week
		if m[1] != "" {
			n, _ = strconv.Atoi(m[1])
		}
		if n >= 1 && n <= 8 {
			return today.AddDate(0, 0, 7*n).Format(dateLayout)
		}
	}
	if reInMonth.MatchString(h) {
		return today.AddDate(0, 1, 0).Format(dateLayout)
	}
	dl, err := time.Parse(dateLayout, deadline)
	if err != nil {
		return today.AddDate(0, 0, RemindNoDeadline).Format(dateLayout)
	}
	at := dl.AddDate(0, 0, -RemindLead(int(dl.Sub(today).Hours()/24)))
	if at.Before(tomorrow) {
		at = tomorrow
	}
	if at.After(dl) { // deadline is today: remind today
		at = today
	}
	return at.Format(dateLayout)
}

// Remind schedules (or moves) the single pending reminder of a card and returns its date.
func (s *Service) Remind(ctx context.Context, id int64, hint string) (string, error) {
	if err := s.exists(ctx, id); err != nil {
		return "", err
	}
	var deadline string
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(deadline, '') FROM opportunities WHERE id = ?`, id).Scan(&deadline); err != nil {
		return "", err
	}
	on := RemindDate(s.now().Local(), deadline, hint)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM reminders WHERE opportunity_id = ? AND sent_at IS NULL`, id); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO reminders (opportunity_id, remind_on, created_at) VALUES (?, ?, ?)`, id, on, s.stamp()); err != nil {
		return "", err
	}
	return on, tx.Commit()
}

// DueReminder is a reminder to send now.
type DueReminder struct {
	ReminderID int64
	Card       Card
}

// DueReminders returns pending reminders whose date has come. Reminders for cards
// that are already closed (skipped, applied, accepted, rejected, deadline passed)
// are cancelled here, so they never fire.
func (s *Service) DueReminders(ctx context.Context) ([]DueReminder, error) {
	today := s.now().Local().Format(dateLayout)
	if _, err := s.DB.ExecContext(ctx, `UPDATE reminders SET sent_at = 'cancelled'
		WHERE sent_at IS NULL AND opportunity_id IN (
			SELECT o.id FROM opportunities o LEFT JOIN opportunity_status st ON st.opportunity_id = o.id
			WHERE COALESCE(st.status, 'new') IN ('skipped', 'applied', 'accepted', 'rejected')
			   OR (o.deadline IS NOT NULL AND o.deadline < ?))`, today); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, opportunity_id FROM reminders
		WHERE sent_at IS NULL AND remind_on <= ? ORDER BY remind_on, id`, today)
	if err != nil {
		return nil, err
	}
	type pair struct{ rid, oid int64 }
	var ps []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.rid, &p.oid); err != nil {
			rows.Close()
			return nil, err
		}
		ps = append(ps, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []DueReminder{}
	for _, p := range ps {
		cs, err := s.cards(ctx, `WHERE o.id = ?`, p.oid)
		if err != nil {
			return nil, err
		}
		if len(cs) == 1 {
			out = append(out, DueReminder{ReminderID: p.rid, Card: cs[0]})
		}
	}
	return out, nil
}

// MarkReminderSent closes a reminder after Telegram accepted the message.
func (s *Service) MarkReminderSent(ctx context.Context, reminderID int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE reminders SET sent_at = ? WHERE id = ?`, s.stamp(), reminderID)
	return err
}

// RestoreReminder brings back the reminder that DueReminders cancelled when the card was
// closed, if its day is still ahead. Returns the date of the pending reminder ("" = none).
func (s *Service) RestoreReminder(ctx context.Context, id int64) (string, error) {
	_, err := s.DB.ExecContext(ctx, `UPDATE reminders SET sent_at = NULL WHERE id = (
			SELECT id FROM reminders WHERE opportunity_id = ?1 AND sent_at = 'cancelled' AND remind_on >= ?2 ORDER BY id DESC LIMIT 1)
		AND NOT EXISTS (SELECT 1 FROM reminders WHERE opportunity_id = ?1 AND sent_at IS NULL)`,
		id, s.now().Local().Format(dateLayout))
	return s.PendingReminder(ctx, id), err
}

// PendingReminder returns the date of a card's pending reminder ("" if none).
func (s *Service) PendingReminder(ctx context.Context, id int64) string {
	var on string
	_ = s.DB.QueryRowContext(ctx, `SELECT remind_on FROM reminders WHERE opportunity_id = ? AND sent_at IS NULL`, id).Scan(&on)
	return on
}

// AgeOK records that the age limit does not apply to the student for this card
// (the AI misread it, or the organizers allow younger people). The cap is lifted
// at once when the AI's own score is known; for older cards (no fit_ai) the
// source items are sent back to the normalizer, which re-scores without the cap.
func (s *Service) AgeOK(ctx context.Context, id int64) (restored bool, err error) {
	if err := s.exists(ctx, id); err != nil {
		return false, err
	}
	var missing string
	var fitAI *int
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(missing, '[]'), fit_ai FROM opportunities WHERE id = ?`, id).Scan(&missing, &fitAI); err != nil {
		return false, err
	}
	var ms []string
	_ = json.Unmarshal([]byte(missing), &ms)
	kept := []string{}
	for _, m := range ms {
		if !strings.HasPrefix(m, "age ") {
			kept = append(kept, m)
		}
	}
	b, _ := json.Marshal(kept)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE opportunities SET age_ok = 1, missing = ?, updated_at = ? WHERE id = ?`, string(b), s.stamp(), id); err != nil {
		return false, err
	}
	if fitAI != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE opportunities SET fit_score = MAX(fit_score, ?) WHERE id = ?`, applyBoosts(*fitAI, boostText(ctx, tx, id)), id); err != nil {
			return false, err
		}
		restored = true
	} else if _, err := tx.ExecContext(ctx, `UPDATE raw_items SET normalized_hash = NULL
		WHERE id IN (SELECT raw_item_id FROM opportunity_sources WHERE opportunity_id = ?) AND gone_at IS NULL`, id); err != nil {
		return false, err
	}
	return restored, tx.Commit()
}

// boostText is the text boosts look at: title + summary of the card.
func boostText(ctx context.Context, tx *sql.Tx, id int64) string {
	var t string
	_ = tx.QueryRowContext(ctx, `SELECT title || ' ' || COALESCE(summary, '') FROM opportunities WHERE id = ?`, id).Scan(&t)
	return t
}

// ---------- fit rules applied by code ----------

// HackathonBoost: the student asked to rank hackathons higher (feedback 30.11.2026).
const HackathonBoost = 15

// MinCardFit: cards scored below this are stored but hidden at once
// (status skipped, reason "source: auto: fit < N"), so they never reach the digest.
const MinCardFit = 15

var hackathonWords = []string{"хакатон", "hackathon", "hack-a-thon", "хакатоні"}

func isHackathon(text string) bool {
	low := strings.ToLower(text)
	for _, w := range hackathonWords {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// applyBoosts adds the student's standing preferences to the AI's score.
func applyBoosts(fit int, text string) int {
	if isHackathon(text) {
		fit += HackathonBoost
	}
	return min(fit, 100)
}

// ---------- in progress, focused ----------

// InProgressResult: the cards worth showing today and how many were held back.
type InProgressResult struct {
	Cards  []Card `json:"cards"`
	Hidden int    `json:"hidden"`
}

// In the digest every day once the deadline is this close; FocusNearDays away or
// less: in the weekly review (Monday); farther or no deadline: every second Monday.
const (
	FocusUrgentDays = 3
	FocusNearDays   = 30
)

// InProgressFocus filters InProgress for the digest. The student already answered
// these cards, so a card comes back only when there is something to do about it:
//
//	deadline in <= 3 days                        every day
//	deadline in <= 30 days                       Mondays
//	later or no deadline (a summer internship)   every second Monday
//	snoozed (reminder set for a later day)       not before the reminder, unless urgent
//
// The rest is counted in Hidden and stays available in /top.
func (s *Service) InProgressFocus(ctx context.Context) (InProgressResult, error) {
	all, err := s.InProgress(ctx)
	if err != nil {
		return InProgressResult{}, err
	}
	res := InProgressResult{Cards: []Card{}}
	now := s.now().Local()
	monday := now.Weekday() == time.Monday
	// Counted from a fixed Monday: ISO week numbers restart in January, so "even week"
	// would skip or double a turn at New Year.
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	weeks := int(day.Sub(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)).Hours()) / (24 * 7)
	today := now.Format(dateLayout)
	for _, c := range all {
		urgent := c.DaysLeft != nil && *c.DaysLeft <= FocusUrgentDays
		near := c.DaysLeft != nil && *c.DaysLeft <= FocusNearDays
		snoozed := s.PendingReminder(ctx, c.ID) > today
		if urgent || (monday && !snoozed && (near || weeks%2 == 0)) {
			res.Cards = append(res.Cards, c)
		} else {
			res.Hidden++
		}
	}
	return res, nil
}
