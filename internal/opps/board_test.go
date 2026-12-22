package opps

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func addCard(t *testing.T, s *Service, title, deadline, status string, fit int) int64 {
	t.Helper()
	r, err := s.DB.Exec(`INSERT INTO opportunities (title, type, deadline, fit_score, created_at, updated_at)
		VALUES (?, 'event', ?, ?, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z')`, title, null(deadline), fit)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := r.LastInsertId()
	if status != "" {
		if _, err := s.DB.Exec(`INSERT INTO status_events (opportunity_id, status, reason, created_at) VALUES (?, ?, 'x', '2026-11-02T00:00:00Z')`, id, status); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func ids(cs []Card) []int64 {
	out := []int64{}
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

func TestBoardAndDeadlines(t *testing.T) {
	s, _ := setup(t) // today = 2026-11-26
	weak := addCard(t, s, "weak", "2026-11-26", "", 5)
	strong := addCard(t, s, "strong", "", "new", 90)
	addCard(t, s, "new but over", "2026-11-25", "new", 90)
	late := addCard(t, s, "applying, missed", "2026-11-20", "applying", 50)
	soon := addCard(t, s, "interested", "2026-12-26", "interested", 50)
	done := addCard(t, s, "accepted", "2026-10-01", "accepted", 50)
	addCard(t, s, "skipped", "2026-12-01", "skipped", 90)
	addCard(t, s, "far", "2026-12-27", "applied", 50)

	b, err := s.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := ids(b)
	if len(got) != 6 || got[0] != strong || got[1] != weak {
		t.Fatalf("board: %v, want 6 cards, first %d then %d", got, strong, weak)
	}
	for _, id := range []int64{late, soon, done} {
		if !slices.Contains(got, id) {
			t.Errorf("board has no card %d", id)
		}
	}
	d, err := s.Deadlines(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{weak, soon}; !slices.Equal(ids(d), want) {
		t.Fatalf("deadlines: %v, want %v", ids(d), want)
	}
}

func TestMoveStatus(t *testing.T) {
	s, _ := setup(t)
	id := addCard(t, s, "card", "", "", 50) // no status event yet = new
	if err := s.MoveStatus(ctx, id, "new", "interested", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.MoveStatus(ctx, id, "new", "applied", ""); !errors.Is(err, ErrStatusChanged) {
		t.Fatalf("stale page: %v, want ErrStatusChanged", err)
	}
	c, _ := s.Cards(ctx, id)
	if c[0].Status != "interested" {
		t.Fatalf("status %q", c[0].Status)
	}
	var labels int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM labels WHERE opportunity_id = ? AND label = 1`, id).Scan(&labels); err != nil || labels != 1 {
		t.Fatalf("labels: %d %v, want 1 (training data, same as from the bot)", labels, err)
	}
	for _, bad := range [][2]string{{"skipped", " "}, {"party", ""}} {
		problems(t, s.MoveStatus(ctx, id, "interested", bad[0], bad[1]))
	}
	problems(t, s.MoveStatus(ctx, 999, "new", "applied", ""))
	s.Now = func() time.Time { return time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC) }
	if err := s.MoveStatus(ctx, id, "interested", "skipped", "нема часу"); err != nil {
		t.Fatal(err)
	}
}
