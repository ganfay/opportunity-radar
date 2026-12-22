// Package opps turns raw items into opportunity cards and tracks their status.
//
// The AI normalizer (through MCP) only proposes data. Everything it sends is
// validated here: enums, lengths, dates, that a link really comes from the
// source item, that the item did not change since it was read. Hard rules
// (age) are applied here, not trusted to the prompt.
package opps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const dateLayout = "2006-01-02"

var (
	Types         = []string{"internship", "grant", "event", "job", "practice", "other"}
	Statuses      = []string{"new", "seen", "interested", "skipped", "applying", "applied", "accepted", "rejected"}
	FeedbackKinds = []string{"note", "fit_wrong", "good_pick", "missed"}
	Formats       = []string{"remote", "offline", "hybrid"}
	PaidValues    = []string{"yes", "no"}
	Languages     = []string{"uk", "en", "both"}
	Efforts       = []string{"one_time", "part_time", "full_time"}
)

// AgeCap is the highest fit score an opportunity can have when its age limit
// is not met by the deadline.
const AgeCap = 20

// ValidationError lists every problem at once, so the AI can fix all in one retry.
type ValidationError struct{ Problems []string }

func (e *ValidationError) Error() string {
	return "invalid input, fix and call again:\n- " + strings.Join(e.Problems, "\n- ")
}

type Service struct {
	DB *sql.DB
	// AdultFrom is the date (YYYY-MM-DD) from which age-limited ("18+") cards are no longer capped. Empty disables the age rule.
	AdultFrom string
	Now       func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) today() string { return s.now().Format(dateLayout) }
func (s *Service) stamp() string { return s.now().UTC().Format(time.RFC3339) }

func null(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// ---------- pending items ----------

type PendingItem struct {
	RawItemID   int64           `json:"raw_item_id"`
	ContentHash string          `json:"content_hash"`
	Source      string          `json:"source"`
	Kind        string          `json:"kind"`
	Where       string          `json:"where"`
	URL         string          `json:"url,omitempty"`
	Title       string          `json:"title"`
	Text        string          `json:"text"`
	Truncated   bool            `json:"truncated,omitempty"`
	Meta        json.RawMessage `json:"meta,omitempty"`
	// Set when this item already belongs to a card: pass it as opportunity_id to update the card.
	OpportunityID int64 `json:"update_opportunity_id,omitempty"`
}

type PendingResult struct {
	AutoSkipped int           `json:"auto_skipped"`
	Remaining   int           `json:"remaining_total"`
	Items       []PendingItem `json:"items"`
}

const maxText = 4000

const pendingWhere = `gone_at IS NULL AND (normalized_hash IS NULL OR normalized_hash <> content_hash)`

// Pending returns items the AI still has to look at. It first skips, without AI,
// what code can decide alone (closed rows, passed deadlines).
func (s *Service) Pending(ctx context.Context, limit int) (PendingResult, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var res PendingResult
	n, err := s.AutoSkip(ctx)
	if err != nil {
		return res, err
	}
	res.AutoSkipped = n
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM raw_items WHERE `+pendingWhere).Scan(&res.Remaining); err != nil {
		return res, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, content_hash, source, kind, parent, url, title, body, meta,
		COALESCE((SELECT opportunity_id FROM opportunity_sources s WHERE s.raw_item_id = raw_items.id ORDER BY opportunity_id LIMIT 1), 0)
		FROM raw_items WHERE `+pendingWhere+` ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return res, err
	}
	defer rows.Close()
	res.Items = []PendingItem{}
	for rows.Next() {
		var it PendingItem
		var meta string
		if err := rows.Scan(&it.RawItemID, &it.ContentHash, &it.Source, &it.Kind, &it.Where, &it.URL, &it.Title, &it.Text, &meta, &it.OpportunityID); err != nil {
			return res, err
		}
		if utf8.RuneCountInString(it.Text) > maxText {
			it.Text = string([]rune(it.Text)[:maxText])
			it.Truncated = true
		}
		if meta != "{}" {
			it.Meta = json.RawMessage(meta)
		}
		res.Items = append(res.Items, it)
	}
	return res, rows.Err()
}

// AutoSkip marks pending Notion rows that are Closed or past their deadline.
func (s *Service) AutoSkip(ctx context.Context) (int, error) {
	type skip struct {
		id     int64
		reason string
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, meta FROM raw_items WHERE kind = 'notion_row' AND `+pendingWhere)
	if err != nil {
		return 0, err
	}
	var skips []skip
	today := s.today()
	for rows.Next() {
		var id int64
		var meta string
		if err := rows.Scan(&id, &meta); err != nil {
			rows.Close()
			return 0, err
		}
		var m struct {
			Status      string `json:"Status"`
			Deadline    string `json:"Deadline"`
			DeadlineEnd string `json:"Deadline end"` // a date range: open until its end
		}
		_ = json.Unmarshal([]byte(meta), &m)
		if m.DeadlineEnd != "" {
			m.Deadline = m.DeadlineEnd
		}
		switch {
		case strings.EqualFold(m.Status, "Closed"):
			skips = append(skips, skip{id, "auto: closed in source"})
		case len(m.Deadline) >= 10 && m.Deadline[:10] < today:
			skips = append(skips, skip{id, "auto: deadline passed"})
		}
	}
	rows.Close() // one connection: close before writing
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(skips) == 0 {
		return 0, nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, sk := range skips {
		if err := s.markSkipped(ctx, tx, sk.id, sk.reason); err != nil {
			return 0, err
		}
	}
	return len(skips), tx.Commit()
}

// markSkipped marks the current version of a raw item as processed. If the item
// already belongs to a card that the owner has not acted on, the card is skipped too.
func (s *Service) markSkipped(ctx context.Context, tx *sql.Tx, rawID int64, reason string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE raw_items SET normalized_hash = content_hash, normalize_note = ? WHERE id = ?`, reason, rawID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at)
		SELECT s.opportunity_id, 'skipped', ?, ? FROM opportunity_sources s
		LEFT JOIN opportunity_status st ON st.opportunity_id = s.opportunity_id
		WHERE s.raw_item_id = ? AND COALESCE(st.status, 'new') IN ('new', 'seen')`,
		"source: "+reason, s.stamp(), rawID)
	return err
}

// Skip records that a raw item is not an opportunity.
func (s *Service) Skip(ctx context.Context, rawID int64, hash, reason string) error {
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n < 3 || n > 300 {
		return &ValidationError{[]string{"reason: 3-300 characters, e.g. \"not an opportunity: club meeting recap\""}}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur string
	err = tx.QueryRowContext(ctx, `SELECT content_hash FROM raw_items WHERE id = ?`, rawID).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return &ValidationError{[]string{fmt.Sprintf("raw_item_id %d does not exist", rawID)}}
	}
	if err != nil {
		return err
	}
	if cur != hash {
		return &ValidationError{[]string{fmt.Sprintf("raw_item_id %d changed since you read it: call pending_items again", rawID)}}
	}
	if err := s.markSkipped(ctx, tx, rawID, reason); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------- save ----------

type SourceRef struct {
	RawItemID   int64  `json:"raw_item_id"`
	ContentHash string `json:"content_hash"`
}

type SaveInput struct {
	OpportunityID int64       `json:"opportunity_id,omitempty"`
	Sources       []SourceRef `json:"sources"`
	Title         string      `json:"title"`
	Org           string      `json:"org,omitempty"`
	Type          string      `json:"type"`
	Deadline      string      `json:"deadline,omitempty"`
	Requirements  string      `json:"requirements,omitempty"`
	Link          string      `json:"link,omitempty"`
	Summary       string      `json:"summary,omitempty"`
	Format        string      `json:"format,omitempty"`
	MinAge        int         `json:"min_age,omitempty"`
	EventStart    string      `json:"event_start,omitempty"` // "YYYY-MM-DD HH:MM", Kyiv time
	EventEnd      string      `json:"event_end,omitempty"`   // "HH:MM", same day
	FitScore      *int        `json:"fit_score"`
	FitReasons    []string    `json:"fit_reasons"`
	Missing       []string    `json:"missing,omitempty"`
	Facts
	// NotDuplicate confirms a new card although a similar one exists.
	NotDuplicate bool `json:"not_duplicate,omitempty"`
}

type SaveResult struct {
	OpportunityID int64    `json:"opportunity_id"`
	Created       bool     `json:"created"`
	FitScore      int      `json:"fit_score"`
	Notes         []string `json:"notes,omitempty"`
}

func checkLen(p *[]string, field, v string, min, max int) {
	if n := utf8.RuneCountInString(v); n < min || n > max {
		if min > 0 {
			*p = append(*p, fmt.Sprintf("%s: %d-%d characters (got %d)", field, min, max, n))
		} else {
			*p = append(*p, fmt.Sprintf("%s: at most %d characters (got %d)", field, max, n))
		}
	}
}

func trimAll(xs []string) []string {
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// Validate checks the card itself (no DB). Exported for tests.
func (in *SaveInput) Validate() []string {
	in.Title, in.Org, in.Type = strings.TrimSpace(in.Title), strings.TrimSpace(in.Org), strings.TrimSpace(in.Type)
	in.Deadline, in.Link, in.Format = strings.TrimSpace(in.Deadline), strings.TrimSpace(in.Link), strings.TrimSpace(in.Format)
	in.Summary, in.Requirements = strings.TrimSpace(in.Summary), strings.TrimSpace(in.Requirements)
	in.FitReasons, in.Missing = trimAll(in.FitReasons), trimAll(in.Missing)

	var p []string
	if len(in.Sources) == 0 || len(in.Sources) > 20 {
		p = append(p, "sources: 1-20 items of {raw_item_id, content_hash} from pending_items")
	}
	if !slices.Contains(Types, in.Type) {
		p = append(p, "type: one of "+strings.Join(Types, ", "))
	}
	checkLen(&p, "title", in.Title, 3, 200)
	checkLen(&p, "org", in.Org, 0, 120)
	checkLen(&p, "summary", in.Summary, 0, 1000)
	checkLen(&p, "requirements", in.Requirements, 0, 1000)
	if in.Format != "" && !slices.Contains(Formats, in.Format) {
		p = append(p, "format: one of "+strings.Join(Formats, ", ")+" or empty")
	}
	if in.Deadline != "" {
		if d, err := time.Parse(dateLayout, in.Deadline); err != nil {
			p = append(p, "deadline: YYYY-MM-DD, or leave it empty when the source gives none")
		} else if d.Year() < 2020 || d.Year() > 2035 {
			p = append(p, "deadline: year looks wrong")
		}
	}
	if in.Link != "" {
		u, err := url.Parse(in.Link)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			p = append(p, "link: absolute http(s) URL or empty")
		}
	}
	if in.FitScore == nil {
		p = append(p, "fit_score: required, 0-100")
	} else if *in.FitScore < 0 || *in.FitScore > 100 {
		p = append(p, "fit_score: 0-100")
	}
	if len(in.FitReasons) == 0 || len(in.FitReasons) > 5 {
		p = append(p, "fit_reasons: 1-5 short reasons")
	}
	if len(in.Missing) > 5 {
		p = append(p, "missing: at most 5 items")
	}
	for _, r := range append(append([]string{}, in.FitReasons...), in.Missing...) {
		checkLen(&p, "each reason", r, 1, 300)
	}
	in.EventStart, in.EventEnd = strings.TrimSpace(in.EventStart), strings.TrimSpace(in.EventEnd)
	if in.EventStart != "" {
		if _, err := time.Parse("2006-01-02 15:04", in.EventStart); err != nil {
			p = append(p, "event_start: \"YYYY-MM-DD HH:MM\" (Kyiv time), or empty when the source gives no exact time")
		}
	}
	if in.EventEnd != "" {
		if _, err := time.Parse("15:04", in.EventEnd); err != nil || in.EventStart == "" {
			p = append(p, "event_end: \"HH:MM\", only together with event_start")
		}
	}
	if in.MinAge < 0 || in.MinAge > 99 {
		p = append(p, "min_age: 0-99 (0 = no age limit)")
	}
	return append(p, in.Facts.Validate()...)
}

// flatten collects every string inside a JSON value (links, contacts, ...).
func flatten(raw string) []string {
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			out = append(out, t)
		case []any:
			for _, x := range t {
				walk(x)
			}
		case map[string]any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(v)
	return out
}

// Save creates a card, or updates one (opportunity_id, or the card the items already belong to).
func (s *Service) Save(ctx context.Context, in SaveInput) (SaveResult, error) {
	var res SaveResult
	if p := in.Validate(); len(p) > 0 {
		return res, &ValidationError{p}
	}
	if in.Deadline != "" && in.Deadline < s.today() {
		return res, &ValidationError{[]string{"deadline " + in.Deadline + " has passed: call skip_item with reason \"deadline passed\" instead"}}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	var p []string
	target := in.OpportunityID
	var haystack []string
	for _, src := range in.Sources {
		var hash, u, body, meta string
		var gone sql.NullString
		var linkedList string
		err := tx.QueryRowContext(ctx, `SELECT content_hash, gone_at, url, body, meta,
			COALESCE((SELECT group_concat(opportunity_id) FROM opportunity_sources s WHERE s.raw_item_id = raw_items.id), '')
			FROM raw_items WHERE id = ?`, src.RawItemID).Scan(&hash, &gone, &u, &body, &meta, &linkedList)
		if errors.Is(err, sql.ErrNoRows) {
			p = append(p, fmt.Sprintf("raw_item_id %d does not exist", src.RawItemID))
			continue
		}
		if err != nil {
			return res, err
		}
		if hash != src.ContentHash {
			p = append(p, fmt.Sprintf("raw_item_id %d changed since you read it: call pending_items again", src.RawItemID))
		}
		if gone.Valid {
			p = append(p, fmt.Sprintf("raw_item_id %d is gone from the source", src.RawItemID))
		}
		// One post may hold several opportunities, so it may already have cards.
		// No opportunity_id: update its only card (an edited post), or, with
		// not_duplicate, add another card from the same post.
		if linkedList != "" {
			var linked []int64
			for _, f := range strings.Split(linkedList, ",") {
				if id, err := strconv.ParseInt(f, 10, 64); err == nil {
					linked = append(linked, id)
				}
			}
			switch {
			case target == 0 && !in.NotDuplicate && len(linked) == 1:
				target = linked[0]
			case target == 0 && !in.NotDuplicate:
				p = append(p, fmt.Sprintf("raw_item_id %d already has cards %s: pass opportunity_id to update one of them, "+
					"or not_duplicate=true if this is another opportunity from the same post", src.RawItemID, linkedList))
			case target != 0 && !in.NotDuplicate && !slices.Contains(linked, target):
				p = append(p, fmt.Sprintf("raw_item_id %d belongs to card(s) %s, not %d", src.RawItemID, linkedList, target))
			}
		}
		haystack = append(haystack, u, body)
		haystack = append(haystack, flatten(meta)...)
	}
	if target != 0 {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunities WHERE id = ?`, target).Scan(&n); err != nil {
			return res, err
		}
		if n == 0 {
			p = append(p, fmt.Sprintf("opportunity_id %d does not exist", target))
		}
	}
	if target == 0 && !in.NotDuplicate {
		dup, err := s.findDuplicate(ctx, tx, in.Title, in.Link, in.Deadline)
		if err != nil {
			return res, err
		}
		if dup != "" {
			p = append(p, dup)
		}
	}
	if in.Link != "" && !slices.ContainsFunc(haystack, func(h string) bool { return strings.Contains(h, in.Link) }) {
		p = append(p, "link: copy it from the source item (its url, text or meta links); never build or guess links")
	}
	if len(p) > 0 {
		return res, &ValidationError{p}
	}

	fitAI := *in.FitScore
	fit := applyBoosts(fitAI, in.Title+" "+in.Summary)
	if fit != fitAI {
		res.Notes = append(res.Notes, fmt.Sprintf("fit_score raised from %d to %d: the student asked to rank hackathons higher", fitAI, fit))
	}
	ageOK := false
	if target != 0 {
		if err := tx.QueryRowContext(ctx, `SELECT age_ok = 1 FROM opportunities WHERE id = ?`, target).Scan(&ageOK); err != nil {
			return res, err
		}
	}
	missing := in.Missing
	if note, ok := s.ageRule(in.MinAge, in.Deadline); ok && !ageOK {
		missing = append(missing, note)
		if fit > AgeCap {
			fit = AgeCap
			res.Notes = append(res.Notes, fmt.Sprintf("fit_score capped at %d by the age rule", AgeCap))
		}
	}
	if in.FitReasons == nil {
		in.FitReasons = []string{}
	}
	if missing == nil {
		missing = []string{}
	}
	reasons, _ := json.Marshal(in.FitReasons)
	miss, _ := json.Marshal(missing)
	now := s.stamp()
	fields := append([]any{in.Title, null(in.Org), in.Type, null(in.Deadline), null(in.Requirements), null(in.Link),
		null(in.Summary), fit, string(reasons), string(miss), in.MinAge, null(in.Format), fitAI,
		null(in.EventStart), null(in.EventEnd)}, in.Facts.columns()...)
	fields = append(fields, now, now)

	if target == 0 {
		r, err := tx.ExecContext(ctx, `INSERT INTO opportunities (title, org, type, deadline, requirements, link, summary,
			fit_score, fit_reasons, missing, min_age, format, fit_ai, event_start, event_end,
			paid, min_year, language, effort, tags, facts_at, updated_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append(fields, now)...)
		if err != nil {
			return res, err
		}
		if target, err = r.LastInsertId(); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, created_at) VALUES (?, 'new', ?)`, target, now); err != nil {
			return res, err
		}
		if fit < MinCardFit && !mlActive(ctx, tx) { // kept for metrics and feedback, never shown (the model decides once it exists)
			if _, err := tx.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at) VALUES (?, 'skipped', ?, ?)`,
				target, autoFitReason, now); err != nil {
				return res, err
			}
			res.Notes = append(res.Notes, fmt.Sprintf("fit below %d: card saved but hidden from the digest", MinCardFit))
		}
		res.Created = true
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE opportunities SET title = ?, org = ?, type = ?, deadline = ?, requirements = ?,
			link = ?, summary = ?, fit_score = ?, fit_reasons = ?, missing = ?, min_age = ?, format = ?, fit_ai = ?,
			event_start = ?, event_end = ?, paid = ?, min_year = ?, language = ?, effort = ?, tags = ?, facts_at = ?, updated_at = ?
			WHERE id = ?`, append(fields, target)...); err != nil {
			return res, err
		}
		if !mlActive(ctx, tx) { // the fit floor follows the new score both ways
			if note, err := s.refloor(ctx, tx, target, fit, now); err != nil {
				return res, err
			} else if note != "" {
				res.Notes = append(res.Notes, note)
			}
		}
	}
	for _, src := range in.Sources {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO opportunity_sources (opportunity_id, raw_item_id) VALUES (?, ?)`, target, src.RawItemID); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE raw_items SET normalized_hash = content_hash, normalize_note = NULL WHERE id = ?`, src.RawItemID); err != nil {
			return res, err
		}
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	res.OpportunityID, res.FitScore = target, fit
	return res, nil
}

// autoFitReason marks a card hidden by the fit floor, not by the student.
var autoFitReason = fmt.Sprintf("source: auto: fit < %d", MinCardFit)

// refloor re-applies the fit floor after an update: a card re-scored below it is
// hidden (if the student has not acted on it), one re-scored above it comes back.
func (s *Service) refloor(ctx context.Context, tx *sql.Tx, id int64, fit int, now string) (string, error) {
	var status, reason string
	err := tx.QueryRowContext(ctx, `SELECT status, COALESCE(reason, '') FROM status_events
		WHERE opportunity_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, id).Scan(&status, &reason)
	if err != nil {
		return "", err
	}
	switch {
	case fit < MinCardFit && (status == "new" || status == "seen"):
		_, err = tx.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at) VALUES (?, 'skipped', ?, ?)`, id, autoFitReason, now)
		return fmt.Sprintf("fit below %d: card hidden from the digest", MinCardFit), err
	case fit >= MinCardFit && status == "skipped" && reason == autoFitReason:
		_, err = tx.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at) VALUES (?, 'new', 'auto: fit raised', ?)`, id, now)
		return fmt.Sprintf("fit now %d: card is back in the digest", fit), err
	}
	return "", nil
}

// normTitle keeps letters and digits only, lowercased: "PM Mission від RetroStyle!" -> "pmmissionвідretrostyle".
func normTitle(t string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(t) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// titleTokens: words of 3+ letters/digits, cut to 5 runes (a crude stem, so
// "гранту"/"грант" and "«Дії»"/"Дії" match). Very common words are dropped.
func titleTokens(t string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(t), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		r := []rune(w)
		if len(r) < 3 || stopWords[w] {
			continue
		}
		if len(r) > 5 {
			r = r[:5]
		}
		out[string(r)] = true
	}
	return out
}

var stopWords = map[string]bool{"від": true, "для": true, "the": true, "and": true, "kse": true, "university": true}

// similarity is the Jaccard index of two token sets. Titles with fewer than 3
// tokens are too short to compare this way (only the exact checks apply).
func similarity(a, b map[string]bool) float64 {
	if len(a) < 3 || len(b) < 3 {
		return 0
	}
	inter := 0
	for w := range a {
		if b[w] {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// findDuplicate looks for an existing card that is probably the same thing:
// same link, same normalized title, a very similar title (>= 0.6), or a similar
// title (>= 0.4) with the same deadline. It only warns: the AI can confirm a
// different opportunity with not_duplicate. Code-enforced, because the AI does
// not always call find_opportunities.
func (s *Service) findDuplicate(ctx context.Context, tx *sql.Tx, title, link, deadline string) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, title, COALESCE(link, ''), COALESCE(deadline, '') FROM opportunities`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	want, wantTok := normTitle(title), titleTokens(title)
	for rows.Next() {
		var id int64
		var t, l, d string
		if err := rows.Scan(&id, &t, &l, &d); err != nil {
			return "", err
		}
		sim := similarity(wantTok, titleTokens(t))
		if normTitle(t) == want || (link != "" && l == link) || sim >= 0.6 || (sim >= 0.4 && deadline != "" && d == deadline) {
			return fmt.Sprintf("looks like a duplicate of opportunity %d (%q): pass opportunity_id %d to merge the sources; "+
				"if it is really a different opportunity, call again with not_duplicate true", id, t, id), nil
		}
	}
	return "", rows.Err()
}

type FeedbackItem struct {
	OpportunityID int64  `json:"opportunity_id,omitempty"`
	Title         string `json:"card_title,omitempty"`
	Kind          string `json:"kind"`
	Text          string `json:"text"`
	CreatedAt     string `json:"created_at"`
}

// RecentFeedback returns the student's feedback, newest first (the AI uses it to score better).
func (s *Service) RecentFeedback(ctx context.Context, days int) ([]FeedbackItem, error) {
	if days <= 0 || days > 365 {
		days = 30
	}
	since := s.now().UTC().AddDate(0, 0, -days).Format(time.RFC3339)
	rows, err := s.DB.QueryContext(ctx, `SELECT COALESCE(f.opportunity_id, 0), COALESCE(o.title, ''), f.kind, f.text, f.created_at
		FROM feedback f LEFT JOIN opportunities o ON o.id = f.opportunity_id
		WHERE f.created_at >= ? ORDER BY f.id DESC LIMIT 100`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FeedbackItem{}
	for rows.Next() {
		var f FeedbackItem
		if err := rows.Scan(&f.OpportunityID, &f.Title, &f.Kind, &f.Text, &f.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ageRule: if the user is too young on the deadline (or the deadline is unknown), say so.
func (s *Service) ageRule(minAge int, deadline string) (string, bool) {
	if s.AdultFrom == "" || minAge < 18 {
		return "", false
	}
	adult, err := time.Parse(dateLayout, s.AdultFrom)
	if err != nil {
		return "", false
	}
	oldEnough := adult.AddDate(minAge-18, 0, 0).Format(dateLayout)
	if deadline != "" && deadline >= oldEnough {
		return "", false
	}
	return fmt.Sprintf("age %d+ required: you reach it on %s, the deadline is %s", minAge, oldEnough, orUnknown(deadline)), true
}

func orUnknown(d string) string {
	if d == "" {
		return "unknown"
	}
	return d
}

// ---------- cards ----------

type Card struct {
	ID           int64    `json:"opportunity_id"`
	Title        string   `json:"title"`
	Org          string   `json:"org,omitempty"`
	Type         string   `json:"type"`
	Deadline     string   `json:"deadline,omitempty"`
	DaysLeft     *int     `json:"days_left,omitempty"`
	Link         string   `json:"link,omitempty"`
	Summary      string   `json:"summary,omitempty"`
	Requirements string   `json:"requirements,omitempty"`
	Format       string   `json:"format,omitempty"`
	MinAge       int      `json:"min_age,omitempty"`
	EventStart   string   `json:"event_start,omitempty"`
	EventEnd     string   `json:"event_end,omitempty"`
	FitScore     int      `json:"fit_score"`
	FitReasons   []string `json:"fit_reasons"`
	Missing      []string `json:"missing,omitempty"`
	Status       string   `json:"status"`
	SourceURLs   []string `json:"source_urls,omitempty"`
	ReminderDue  string   `json:"reminder_due,omitempty"`
	StatusAt     string   `json:"-"`    // when the status last changed (RFC3339, "" = never)
	ImageID      int64    `json:"-"`    // post whose picture illustrates the card: the first one linked to it (0 = none)
	P            float64  `json:"ml_p"` // model: P(the owner wants to see it); -1 = not scored yet
}

const cardSelect = `SELECT o.id, o.title, COALESCE(o.org, ''), o.type, COALESCE(o.deadline, ''), COALESCE(o.link, ''),
	COALESCE(o.summary, ''), COALESCE(o.requirements, ''), COALESCE(o.format, ''), COALESCE(o.min_age, 0),
	COALESCE(o.event_start, ''), COALESCE(o.event_end, ''),
	COALESCE(o.fit_score, 0), COALESCE(o.fit_reasons, '[]'), COALESCE(o.missing, '[]'), COALESCE(st.status, 'new'),
	COALESCE(st.created_at, ''),
	(SELECT json_group_array(r.url) FROM opportunity_sources s JOIN raw_items r ON r.id = s.raw_item_id
	 WHERE s.opportunity_id = o.id AND r.url <> ''),
	COALESCE((SELECT i.raw_item_id FROM opportunity_sources s JOIN raw_images i ON i.raw_item_id = s.raw_item_id
	 WHERE s.opportunity_id = o.id AND i.data IS NOT NULL ORDER BY s.rowid LIMIT 1), 0),
	COALESCE(ms.p, -1)
	FROM opportunities o LEFT JOIN opportunity_status st ON st.opportunity_id = o.id
	LEFT JOIN ml_scores ms ON ms.opportunity_id = o.id `

func (s *Service) cards(ctx context.Context, tail string, args ...any) ([]Card, error) {
	rows, err := s.DB.QueryContext(ctx, cardSelect+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Card{}
	today, _ := time.Parse(dateLayout, s.today())
	for rows.Next() {
		var c Card
		var reasons, missing, urls string
		if err := rows.Scan(&c.ID, &c.Title, &c.Org, &c.Type, &c.Deadline, &c.Link, &c.Summary, &c.Requirements,
			&c.Format, &c.MinAge, &c.EventStart, &c.EventEnd, &c.FitScore, &reasons, &missing, &c.Status, &c.StatusAt, &urls, &c.ImageID, &c.P); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(reasons), &c.FitReasons)
		_ = json.Unmarshal([]byte(missing), &c.Missing)
		_ = json.Unmarshal([]byte(urls), &c.SourceURLs)
		if d, err := time.Parse(dateLayout, c.Deadline); err == nil {
			n := int(d.Sub(today).Hours() / 24)
			c.DaysLeft = &n
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const openStatuses = `COALESCE(st.status, 'new') IN ('new', 'seen', 'interested')`

// Top returns open cards with fit >= minFit: the model's score first (Gemini's fit when not scored), then the nearest deadline.
// fresh = only cards the student has not acted on and that were never in a digest
// (so the daily digest does not repeat itself).
func (s *Service) Top(ctx context.Context, n, minFit int, fresh bool) ([]Card, error) {
	if n <= 0 || n > 50 {
		n = 10
	}
	where := `WHERE ` + openStatuses
	if fresh {
		where = `WHERE COALESCE(st.status, 'new') = 'new'
			AND NOT EXISTS (SELECT 1 FROM digest_shown d WHERE d.opportunity_id = o.id)`
	}
	return s.cards(ctx, where+` AND (o.deadline IS NULL OR o.deadline >= ?) AND o.fit_score >= ?
		ORDER BY COALESCE(ms.p, o.fit_score / 100.0) DESC, o.deadline IS NULL, o.deadline, o.id DESC LIMIT ?`, s.today(), minFit, n)
}

// InProgress returns open cards the student marked interested or applying:
// they stay in every digest until applied/skipped or the deadline passes, so nothing is forgotten.
func (s *Service) InProgress(ctx context.Context) ([]Card, error) {
	return s.cards(ctx, `WHERE st.status IN ('interested', 'applying') AND (o.deadline IS NULL OR o.deadline >= ?)
		ORDER BY o.deadline IS NULL, o.deadline, o.fit_score DESC`, s.today())
}

// Later makes a card come back in the next digest as if it were new.
func (s *Service) Later(ctx context.Context, id int64) error {
	if err := s.exists(ctx, id); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM digest_shown WHERE opportunity_id = ?`, id); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at) VALUES (?, 'new', 'later', ?)`, id, s.stamp()); err != nil {
		return err
	}
	return s.labelStatus(ctx, s.DB, id, "new", "later")
}

// MarkShown records which cards went out in today's digest (metrics: shown -> interested -> applied).
func (s *Service) MarkShown(ctx context.Context, ids []int64) (int, error) {
	if len(ids) == 0 || len(ids) > 50 {
		return 0, &ValidationError{[]string{"opportunity_ids: 1-50 ids"}}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, id := range ids {
		r, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO digest_shown (opportunity_id, shown_on)
			SELECT id, ? FROM opportunities WHERE id = ?`, s.today(), id)
		if err != nil {
			return 0, err
		}
		k, _ := r.RowsAffected()
		n += int(k)
	}
	return n, tx.Commit()
}

// Find searches cards by title, org or link (for merging duplicates).
func (s *Service) Find(ctx context.Context, query string, limit int) ([]Card, error) {
	query = strings.TrimSpace(query)
	if n := utf8.RuneCountInString(query); n < 2 || n > 100 {
		return nil, &ValidationError{[]string{"query: 2-100 characters"}}
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	q := "%" + query + "%"
	return s.cards(ctx, `WHERE o.title LIKE ? OR o.org LIKE ? OR o.link LIKE ? ORDER BY o.updated_at DESC LIMIT ?`, q, q, q, limit)
}

// Upcoming returns cards worth a deadline reminder in the next `days` days.
// ReminderDue says which reminder ('7d' or '2d') has not been sent yet.
func (s *Service) Upcoming(ctx context.Context, days int) ([]Card, error) {
	if days <= 0 || days > 60 {
		days = 7
	}
	today := s.now()
	cs, err := s.cards(ctx, `WHERE o.deadline IS NOT NULL AND o.deadline BETWEEN ? AND ?
		AND COALESCE(st.status, 'new') IN ('new', 'seen', 'interested', 'applying')
		AND (o.fit_score >= 50 OR o.type IN ('grant', 'internship', 'practice') OR st.status IN ('interested', 'applying'))
		ORDER BY o.deadline, o.fit_score DESC`, today.Format(dateLayout), today.AddDate(0, 0, days).Format(dateLayout))
	if err != nil {
		return nil, err
	}
	sent := map[int64]map[string]bool{}
	rows, err := s.DB.QueryContext(ctx, `SELECT opportunity_id, kind FROM reminders_sent`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			rows.Close()
			return nil, err
		}
		if sent[id] == nil {
			sent[id] = map[string]bool{}
		}
		sent[id][kind] = true
	}
	rows.Close()
	for i, c := range cs {
		switch left := *c.DaysLeft; {
		case left <= 2 && !sent[c.ID]["2d"]:
			cs[i].ReminderDue = "2d"
		case left <= 7 && left > 2 && !sent[c.ID]["7d"]:
			cs[i].ReminderDue = "7d"
		}
	}
	return cs, rows.Err()
}

// AwaitsAnswer: the card was shown on an earlier day and he has said nothing about it,
// neither by a status nor by 👍/👎. Cards first shown today had no time to be answered.
func (s *Service) AwaitsAnswer(ctx context.Context, id int64) bool {
	var ok bool
	_ = s.DB.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM digest_shown WHERE opportunity_id = ?1 AND shown_on < ?2)
		AND NOT EXISTS (SELECT 1 FROM labels WHERE opportunity_id = ?1 AND origin <> 'status')`,
		id, s.now().Format(dateLayout)).Scan(&ok)
	return ok
}

// Title returns a card title ("" if missing).
func (s *Service) Title(ctx context.Context, id int64) string {
	var t string
	_ = s.DB.QueryRowContext(ctx, `SELECT title FROM opportunities WHERE id = ?`, id).Scan(&t)
	return t
}

func (s *Service) exists(ctx context.Context, id int64) error {
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunities WHERE id = ?`, id).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return &ValidationError{[]string{fmt.Sprintf("opportunity_id %d does not exist", id)}}
	}
	return nil
}

// MarkReminded records a sent reminder so it is never sent twice.
func (s *Service) MarkReminded(ctx context.Context, id int64, kind string) error {
	if kind != "7d" && kind != "2d" {
		return &ValidationError{[]string{"kind: 7d or 2d"}}
	}
	if err := s.exists(ctx, id); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO reminders_sent (opportunity_id, kind, sent_at) VALUES (?, ?, ?)`, id, kind, s.stamp())
	return err
}

// validateStatus checks a status change. "skipped" needs a reason: it is training data.
func validateStatus(status, reason string) error {
	var p []string
	if !slices.Contains(Statuses, status) {
		p = append(p, "status: one of "+strings.Join(Statuses, ", "))
	}
	if status == "skipped" && reason == "" {
		p = append(p, "reason: required for skipped (why it does not fit)")
	}
	checkLen(&p, "reason", reason, 0, 500)
	if len(p) > 0 {
		return &ValidationError{p}
	}
	return nil
}

// SetStatus appends a status event.
func (s *Service) SetStatus(ctx context.Context, id int64, status, reason string) error {
	reason = strings.TrimSpace(reason)
	if err := validateStatus(status, reason); err != nil {
		return err
	}
	if err := s.exists(ctx, id); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at) VALUES (?, ?, ?, ?)`,
		id, status, null(reason), s.stamp()); err != nil {
		return err
	}
	return s.labelStatus(ctx, s.DB, id, status, reason)
}

// AddFeedback stores a note about the radar's choices (opportunityID 0 = general).
func (s *Service) AddFeedback(ctx context.Context, id int64, kind, text string) (int64, error) {
	text = strings.TrimSpace(text)
	var p []string
	if !slices.Contains(FeedbackKinds, kind) {
		p = append(p, "kind: one of "+strings.Join(FeedbackKinds, ", "))
	}
	checkLen(&p, "text", text, 1, 2000)
	if len(p) > 0 {
		return 0, &ValidationError{p}
	}
	var ref any
	if id != 0 {
		if err := s.exists(ctx, id); err != nil {
			return 0, err
		}
		ref = id
	}
	r, err := s.DB.ExecContext(ctx, `INSERT INTO feedback (opportunity_id, kind, text, created_at) VALUES (?, ?, ?, ?)`, ref, kind, text, s.stamp())
	if err != nil {
		return 0, err
	}
	if id != 0 && (kind == "good_pick" || kind == "missed") { // "I wanted to see this"
		one, origin := 1, "status"
		if kind == "missed" {
			origin = "missed"
		}
		if err := s.addLabel(ctx, s.DB, id, 0, &one, origin, kind); err != nil {
			return 0, err
		}
	}
	return r.LastInsertId()
}

// Cards returns one card by id (any status), for the bot's card view.
func (s *Service) Cards(ctx context.Context, id int64) ([]Card, error) {
	return s.cards(ctx, `WHERE o.id = ?`, id)
}

// CalendarEvent returns the card's calendar event id ("" = none).
func (s *Service) CalendarEvent(ctx context.Context, id int64) string {
	var ev sql.NullString
	_ = s.DB.QueryRowContext(ctx, `SELECT calendar_event_id FROM opportunities WHERE id = ?`, id).Scan(&ev)
	return ev.String
}

// SetCalendarEvent stores (or clears, with "") the card's calendar event id.
func (s *Service) SetCalendarEvent(ctx context.Context, id int64, eventID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE opportunities SET calendar_event_id = ? WHERE id = ?`, null(eventID), id)
	return err
}
