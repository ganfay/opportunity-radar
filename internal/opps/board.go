package opps

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// notRejected: he can say no without a status, with 👎 in /label or under the digest.
// Such a card stays "new", but it must not come back to him as new. Search still finds it.
const notRejected = `NOT (COALESCE(st.status, 'new') IN ('new', 'seen') AND COALESCE(
	(SELECT l.label FROM labels l WHERE l.opportunity_id = o.id ORDER BY l.id DESC LIMIT 1), 1) = 0)`

// Board returns the cards of the web board: open cards the student has not answered
// (only while the deadline is ahead, and not after 👎), and every card he acted on, except skipped ones.
// A passed deadline does not hide an "interested"/"applying" card: he must see he missed it.
// Best new cards first, the rest by the nearest deadline.
func (s *Service) Board(ctx context.Context) ([]Card, error) {
	return s.withPictures(ctx)(s.cards(ctx, `WHERE COALESCE(st.status, 'new') <> 'skipped'
		AND (COALESCE(st.status, 'new') NOT IN ('new', 'seen') OR o.deadline IS NULL OR o.deadline >= ?)
		AND `+notRejected+`
		ORDER BY CASE WHEN COALESCE(st.status, 'new') IN ('new', 'seen') THEN COALESCE(ms.p, o.fit_score / 100.0) END DESC,
			o.deadline IS NULL, o.deadline, o.id DESC`, s.today()))
}

// Search returns cards of any status (skipped too) that contain every word of the query in
// the title, organisation, summary or requirements. Newest first, at most limit.
// The match is done here, not with LIKE: SQLite ignores letter case only for Latin.
func (s *Service) Search(ctx context.Context, query string, limit int) ([]Card, error) {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return nil, nil
	}
	all, err := s.cards(ctx, `ORDER BY o.id DESC`)
	if err != nil {
		return nil, err
	}
	var out []Card
	for _, c := range all {
		text := strings.ToLower(strings.Join([]string{c.Title, c.Org, c.Summary, c.Requirements}, "\n"))
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
			if out = append(out, c); len(out) == limit {
				break
			}
		}
	}
	return s.withPictures(ctx)(out, nil)
}

// Deadlines returns undecided and in-progress cards with a deadline in the next `days`
// days (today included). Unlike Upcoming, it does not drop low-fit cards.
func (s *Service) Deadlines(ctx context.Context, days int) ([]Card, error) {
	return s.withPictures(ctx)(s.cards(ctx, `WHERE o.deadline BETWEEN ? AND ?
		AND COALESCE(st.status, 'new') IN ('new', 'seen', 'interested', 'applying') AND `+notRejected+`
		ORDER BY o.deadline, o.fit_score DESC, o.id`, s.today(), s.now().AddDate(0, 0, days).Format(dateLayout)))
}

// ErrStatusChanged: the card is no longer in the status the caller saw.
var ErrStatusChanged = errors.New("the card status has changed")

// MoveStatus is SetStatus for a page that may be stale: it changes the status only if it
// is still `from`, so an old browser tab cannot undo an answer given in Telegram.
// Repeating a move that is already done (double click) is fine and records nothing.
func (s *Service) MoveStatus(ctx context.Context, id int64, from, to, reason string) error {
	reason = strings.TrimSpace(reason)
	if err := validateStatus(to, reason); err != nil {
		return err
	}
	if err := s.exists(ctx, id); err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil) // takes the write lock: the bot is another process
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now, nowReason := "new", ""
	err = tx.QueryRowContext(ctx, `SELECT status, COALESCE(reason, '') FROM opportunity_status WHERE opportunity_id = ?`, id).Scan(&now, &nowReason)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// Skipped by someone else for another reason is not the same move: his reason is training data.
	if now == to && (to != "skipped" || nowReason == reason) {
		return nil
	}
	if now != from {
		return ErrStatusChanged
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at) VALUES (?, ?, ?, ?)`,
		id, to, null(reason), s.stamp()); err != nil {
		return err
	}
	if to == "new" || to == "seen" {
		err = s.unlabelStatus(ctx, tx, id)
	} else {
		err = s.labelStatus(ctx, tx, id, to, reason)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// explicitLabel: he gave this answer himself (👍/👎, /label, "#id пізніше"); the rest is
// implied by a status, either live ("status") or from the history ("backfill").
const explicitLabel = `(origin NOT IN ('status', 'backfill') OR COALESCE(note, '') = 'new later'
	OR COALESCE(note, '') LIKE 'good_pick%' OR COALESCE(note, '') LIKE 'missed%')`

// unlabelStatus: the card is back to "not answered", so the label its old status implied
// must not train the model. His last explicit answer (👍/👎, /label) counts again;
// without one the label becomes empty ("не знаю").
func (s *Service) unlabelStatus(ctx context.Context, tx *sql.Tx, id int64) error {
	var explicit bool
	err := tx.QueryRowContext(ctx, `SELECT `+explicitLabel+` FROM labels WHERE opportunity_id = ? ORDER BY id DESC LIMIT 1`, id).Scan(&explicit)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && explicit) {
		return nil
	}
	if err != nil {
		return err
	}
	r, err := tx.ExecContext(ctx, `INSERT INTO labels (opportunity_id, label, origin, note, created_at)
		SELECT opportunity_id, label, origin, note, ? FROM labels
		WHERE opportunity_id = ? AND `+explicitLabel+` ORDER BY id DESC LIMIT 1`, s.stamp(), id)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return s.addLabel(ctx, tx, id, 0, nil, "status", "undo")
}

// Image returns the picture of a post, only if a card uses that post (nil = none).
func (s *Service) Image(ctx context.Context, rawItemID int64) (jpeg []byte, key string, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT data, key FROM raw_images WHERE raw_item_id = ?1 AND data IS NOT NULL
		AND EXISTS (SELECT 1 FROM opportunity_sources WHERE raw_item_id = ?1)`, rawItemID).Scan(&jpeg, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	return jpeg, key, err
}

// withPictures wraps a card query and gives every card the picture of one of its posts.
// A card can be linked to several posts, also to a wrong one (the AI merges duplicates),
// so the post that shares most words with the card title wins; on a tie, the first linked.
func (s *Service) withPictures(ctx context.Context) func([]Card, error) ([]Card, error) {
	return func(cards []Card, err error) ([]Card, error) {
		if err != nil || len(cards) == 0 {
			return cards, err
		}
		at := make(map[int64]*Card, len(cards))
		words := make(map[int64]map[string]bool, len(cards))
		best := map[int64]int{}
		for i := range cards {
			at[cards[i].ID] = &cards[i]
			words[cards[i].ID] = titleTokens(cards[i].Title)
		}
		rows, err := s.DB.QueryContext(ctx, `SELECT s.opportunity_id, i.raw_item_id, i.width, i.height, r.title || ' ' || r.body
			FROM raw_images i JOIN opportunity_sources s ON s.raw_item_id = i.raw_item_id JOIN raw_items r ON r.id = i.raw_item_id
			WHERE i.data IS NOT NULL ORDER BY s.rowid`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, raw int64
			var w, h int
			var text string
			if err := rows.Scan(&id, &raw, &w, &h, &text); err != nil {
				return nil, err
			}
			c := at[id]
			if c == nil {
				continue
			}
			common := 0
			for t := range titleTokens(text) {
				if words[id][t] {
					common++
				}
			}
			if c.ImageID == 0 || common > best[id] {
				c.ImageID, best[id] = raw, common
				c.ImageOdd = 10*w > 27*h || 10*w < 12*h
			}
		}
		return cards, rows.Err()
	}
}
