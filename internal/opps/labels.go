package opps

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Labels are the training data for the ML model (ml/, Python). A label answers
// "did the owner want to see this?", not "will he apply": "не встигаю" means the topic
// matters, so it is 1. Labels come from his own actions only; code and AI skips
// ("source: ...") are never labels.

// RawAuditSize: how many posts the AI threw away go into /label, to measure what
// the AI filter misses.
const RawAuditSize = 30

// timeReasons: "skipped, but the topic is right" (no time, later, already done).
var timeReasons = []string{"не встига", "пізніше", "later", "вже зробив", "вже подав", "вже був", "вже є"}

var (
	// Whole words only (Go's \b knows ASCII letters only): "час" is also inside "участь",
	// and "не " is also the end of "мене ".
	noTime = regexp.MustCompile(`нема[єю]?\s(?:[^,.;]{0,25}[^\p{L},.;])?час[уі]?(?:\P{L}|$)`) // "немаю зараз вільного часу"
	dull   = regexp.MustCompile(`(?:^|\P{L})не\s([^,.;]{0,20})цікав`)                         // "не прям шоб так цікаво"
)

// notInterested: the reason says the topic itself is not interesting. It wins over "no
// time" in the same reason ("нема часу + не прям шоб так цікаво").
func notInterested(reason string) bool {
	if strings.Contains(reason, "нецікав") {
		return true
	}
	m := dull.FindStringSubmatch(reason)
	// "не встигаю але цікаво" is the opposite
	return m != nil && !strings.Contains(m[1], "встиг") && !strings.Contains(m[1], "але")
}

// LabelFor maps a status change to a label. ok = false: the event says nothing
// about what the owner wants to see (system skips, duplicates, new/seen).
func LabelFor(status, reason string) (label int, ok bool) {
	r := strings.ToLower(strings.TrimSpace(reason))
	switch status {
	case "interested", "applying", "applied", "accepted", "rejected":
		return 1, true
	case "new":
		return 1, r == "later" // "#id пізніше": show it again
	case "skipped":
		if strings.HasPrefix(r, "source:") || strings.Contains(r, "дубл") || strings.Contains(r, "duplicate") {
			return 0, false
		}
		if notInterested(r) {
			return 0, true
		}
		if r == "вже" || noTime.MatchString(r) {
			return 1, true
		}
		for _, w := range timeReasons {
			if strings.Contains(r, w) {
				return 1, true
			}
		}
		return 0, true
	}
	return 0, false
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type labelDB interface {
	execer
	queryer
}

// addLabel appends a label row. label nil = "не знаю" (kept, but not trained on).
func (s *Service) addLabel(ctx context.Context, db execer, oppID, rawID int64, label *int, origin, note string) error {
	var opp, raw, l any
	if oppID != 0 {
		opp = oppID
	}
	if rawID != 0 {
		raw = rawID
	}
	if label != nil {
		l = *label
	}
	_, err := db.ExecContext(ctx, `INSERT INTO labels (opportunity_id, raw_item_id, label, origin, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, opp, raw, l, origin, null(note), s.stamp())
	return err
}

// labelStatus records the label implied by a status change, if any.
func (s *Service) labelStatus(ctx context.Context, db labelDB, id int64, status, reason string) error {
	l, ok := LabelFor(status, reason)
	if !ok {
		return nil
	}
	// "skipped" after "interested"/"applying" means "read it, decided against it":
	// he did want to SEE it, so a 1 from his earlier action stays the label.
	if status == "skipped" && l == 0 {
		var prev sql.NullInt64
		var origin string
		err := db.QueryRowContext(ctx, `SELECT label, origin FROM labels WHERE opportunity_id = ? ORDER BY id DESC LIMIT 1`, id).Scan(&prev, &origin)
		if err == nil && origin == "status" && prev.Valid && prev.Int64 == 1 {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return s.addLabel(ctx, db, id, 0, &l, "status", strings.TrimSpace(status+" "+reason))
}

// SetLabel stores an answer from the /label mode: exactly one of oppID / rawID.
func (s *Service) SetLabel(ctx context.Context, oppID, rawID int64, label *int) error {
	return s.checkLabel(ctx, oppID, rawID, label, "label")
}

func (s *Service) checkLabel(ctx context.Context, oppID, rawID int64, label *int, origin string) error {
	if (oppID == 0) == (rawID == 0) {
		return &ValidationError{[]string{"label: give a card or a raw item, not both"}}
	}
	if oppID != 0 {
		if err := s.exists(ctx, oppID); err != nil {
			return err
		}
	} else {
		var n int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM raw_items WHERE id = ?`, rawID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return &ValidationError{[]string{fmt.Sprintf("raw_item_id %d does not exist", rawID)}}
		}
	}
	return s.addLabel(ctx, s.DB, oppID, rawID, label, origin, "")
}

// SetLabelFrom is SetLabel with the origin: "label" (/label mode), "explore" (🎲 in
// the digest, random) or "review" (weekly review of the closest hidden calls).
func (s *Service) SetLabelFrom(ctx context.Context, oppID, rawID int64, label *int, origin string) error {
	return s.checkLabel(ctx, oppID, rawID, label, origin)
}

// BackfillLabels turns history into labels for cards that have none yet: the
// newest status event or feedback that says something (see LabelFor). Safe to run
// again: a card with any label is left alone.
func (s *Service) BackfillLabels(ctx context.Context) (int, error) {
	type ev struct {
		id                   int64
		kind, status, reason string
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT e.opportunity_id, 'status', e.status, COALESCE(e.reason, ''), e.created_at, e.id FROM status_events e
		UNION ALL
		SELECT f.opportunity_id, 'feedback', f.kind, f.text, f.created_at, f.id FROM feedback f
		WHERE f.opportunity_id IS NOT NULL AND f.kind IN ('good_pick', 'missed')
		ORDER BY 5 DESC, 6 DESC`)
	if err != nil {
		return 0, err
	}
	var evs []ev
	for rows.Next() {
		var e ev
		var at string
		var rowID int64
		if err := rows.Scan(&e.id, &e.kind, &e.status, &e.reason, &at, &rowID); err != nil {
			rows.Close()
			return 0, err
		}
		evs = append(evs, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	labeled := map[int64]bool{}
	lr, err := s.DB.QueryContext(ctx, `SELECT DISTINCT opportunity_id FROM labels WHERE opportunity_id IS NOT NULL`)
	if err != nil {
		return 0, err
	}
	for lr.Next() {
		var id int64
		if err := lr.Scan(&id); err != nil {
			lr.Close()
			return 0, err
		}
		labeled[id] = true
	}
	lr.Close()

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, e := range evs { // newest first: the first event that says something wins
		if labeled[e.id] {
			continue
		}
		l, ok := 1, true // good_pick, missed
		if e.kind == "status" {
			l, ok = LabelFor(e.status, e.reason)
		}
		if !ok {
			continue
		}
		note := strings.TrimSpace(e.status + " " + clipRunes(e.reason, 80))
		if err := s.addLabel(ctx, tx, e.id, 0, &l, "backfill", note); err != nil {
			return 0, err
		}
		labeled[e.id] = true
		n++
	}
	return n, tx.Commit()
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ---------- /label mode ----------

// LabelTask is the next thing to label: a card, or a raw post the AI threw away.
type LabelTask struct {
	Card      *Card
	Raw       *RawPost
	Remaining int // including this one
}

type RawPost struct {
	ID     int64
	Source string
	Where  string
	URL    string
	Title  string
	Body   string
	AINote string // why the AI skipped it
}

// cards that still need a label: never labeled and not a duplicate of another card.
const unlabeledCards = `o.id NOT IN (SELECT opportunity_id FROM labels WHERE opportunity_id IS NOT NULL)
	AND NOT EXISTS (SELECT 1 FROM status_events e WHERE e.opportunity_id = o.id AND (e.reason LIKE '%дубл%' OR e.reason LIKE '%Дубл%' OR e.reason LIKE '%ДУБЛ%' OR e.reason LIKE '%duplicate%'))` // LIKE ignores case for ASCII only

// posts the AI decided were not opportunities (code skips and expired posts are left out).
const aiSkippedRaw = `r.normalize_note IS NOT NULL AND r.normalize_note NOT LIKE 'auto:%'
	AND r.normalize_note NOT LIKE '%deadline passed%' AND r.gone_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM opportunity_sources s WHERE s.raw_item_id = r.id)
	AND r.id NOT IN (SELECT raw_item_id FROM labels WHERE raw_item_id IS NOT NULL)`

// NextToLabel returns the next card (newest first), then up to RawAuditSize random
// posts the AI skipped. Task with neither Card nor Raw = all done.
func (s *Service) NextToLabel(ctx context.Context) (LabelTask, error) {
	var t LabelTask
	var cards, rawDone, rawLeft int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunities o WHERE `+unlabeledCards).Scan(&cards); err != nil {
		return t, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM labels WHERE raw_item_id IS NOT NULL AND origin = 'label'`).Scan(&rawDone); err != nil {
		return t, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM raw_items r WHERE `+aiSkippedRaw).Scan(&rawLeft); err != nil {
		return t, err
	}
	rawLeft = min(rawLeft, max(RawAuditSize-rawDone, 0))
	t.Remaining = cards + rawLeft
	if cards > 0 {
		cs, err := s.cards(ctx, `WHERE `+unlabeledCards+` ORDER BY o.id DESC LIMIT 1`)
		if err != nil || len(cs) == 0 {
			return t, err
		}
		t.Card = &cs[0]
		return t, nil
	}
	if rawLeft == 0 {
		return t, nil
	}
	var p RawPost
	err := s.DB.QueryRowContext(ctx, `SELECT r.id, r.source, r.parent, r.url, r.title, r.body, r.normalize_note
		FROM raw_items r WHERE `+aiSkippedRaw+` ORDER BY random() LIMIT 1`).
		Scan(&p.ID, &p.Source, &p.Where, &p.URL, &p.Title, &p.Body, &p.AINote)
	if errors.Is(err, sql.ErrNoRows) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	t.Raw = &p
	return t, nil
}

// LabelCounts: the newest label per item (what training will see).
type LabelCounts struct {
	Items, Positive, Negative, Unsure int
	FromAIFilter                      int // raw posts the AI skipped, labeled 1 (AI filter misses)
}

func (s *Service) LabelCounts(ctx context.Context) (LabelCounts, error) {
	var c LabelCounts
	err := s.DB.QueryRowContext(ctx, `
		WITH latest AS (
			SELECT l.* FROM labels l WHERE l.id = (SELECT MAX(id) FROM labels x
				WHERE x.opportunity_id IS l.opportunity_id AND x.raw_item_id IS l.raw_item_id))
		SELECT COUNT(*), COALESCE(SUM(label = 1), 0), COALESCE(SUM(label = 0), 0), COALESCE(SUM(label IS NULL), 0),
			COALESCE(SUM(raw_item_id IS NOT NULL AND label = 1), 0)
		FROM latest`).Scan(&c.Items, &c.Positive, &c.Negative, &c.Unsure, &c.FromAIFilter)
	return c, err
}
