package opps

import (
	"context"
	"errors"
	"strings"
)

// Board returns the cards of the web board: open cards the student has not answered
// (only while the deadline is ahead), and every card he acted on, except skipped ones.
// A passed deadline does not hide an "interested"/"applying" card: he must see he missed it.
// Best new cards first, the rest by the nearest deadline.
func (s *Service) Board(ctx context.Context) ([]Card, error) {
	return s.cards(ctx, `WHERE COALESCE(st.status, 'new') <> 'skipped'
		AND (COALESCE(st.status, 'new') NOT IN ('new', 'seen') OR o.deadline IS NULL OR o.deadline >= ?)
		ORDER BY CASE WHEN COALESCE(st.status, 'new') IN ('new', 'seen') THEN COALESCE(ms.p, o.fit_score / 100.0) END DESC,
			o.deadline IS NULL, o.deadline, o.id DESC`, s.today())
}

// Deadlines returns undecided and in-progress cards with a deadline in the next `days`
// days (today included). Unlike Upcoming, it does not drop low-fit cards.
func (s *Service) Deadlines(ctx context.Context, days int) ([]Card, error) {
	return s.cards(ctx, `WHERE o.deadline BETWEEN ? AND ?
		AND COALESCE(st.status, 'new') IN ('new', 'seen', 'interested', 'applying')
		ORDER BY o.deadline, o.fit_score DESC, o.id`, s.today(), s.now().AddDate(0, 0, days).Format(dateLayout))
}

// ErrStatusChanged: the card is no longer in the status the caller saw.
var ErrStatusChanged = errors.New("the card status has changed")

// MoveStatus is SetStatus for a page that may be stale: it changes the status only if it
// is still `from`, so an old browser tab cannot undo an answer given in Telegram.
// The check and the write are one statement (the bot is another process).
func (s *Service) MoveStatus(ctx context.Context, id int64, from, to, reason string) error {
	reason = strings.TrimSpace(reason)
	if err := validateStatus(to, reason); err != nil {
		return err
	}
	if err := s.exists(ctx, id); err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at)
		SELECT ?1, ?2, ?3, ?4
		WHERE COALESCE((SELECT status FROM opportunity_status WHERE opportunity_id = ?1), 'new') = ?5`,
		id, to, null(reason), s.stamp(), from)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrStatusChanged
	}
	if err := s.labelStatus(ctx, tx, id, to, reason); err != nil {
		return err
	}
	return tx.Commit()
}
