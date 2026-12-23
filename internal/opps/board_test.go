package opps

import (
	"database/sql"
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

func lastLabel(t *testing.T, s *Service, id int64) (label sql.NullInt64, origin string) {
	t.Helper()
	if err := s.DB.QueryRow(`SELECT label, origin FROM labels WHERE opportunity_id = ? ORDER BY id DESC LIMIT 1`, id).Scan(&label, &origin); err != nil {
		t.Fatal(err)
	}
	return label, origin
}

// A slip of the mouse must not teach the model that the card was interesting.
func TestUndoneMoveLeavesNoLabel(t *testing.T) {
	s, _ := setup(t)
	move := func(id int64, from, to, reason string) {
		t.Helper()
		if err := s.MoveStatus(ctx, id, from, to, reason); err != nil {
			t.Fatal(err)
		}
	}
	id := addCard(t, s, "slip", "", "", 50)
	move(id, "new", "interested", "")
	move(id, "interested", "new", "")
	if l, _ := lastLabel(t, s, id); l.Valid {
		t.Fatalf("label after undo: %d, want empty", l.Int64)
	}
	move(id, "new", "skipped", "не мій профіль")
	if l, _ := lastLabel(t, s, id); !l.Valid || l.Int64 != 0 {
		t.Fatalf("label after a real skip: %+v, want 0", l)
	}

	liked := addCard(t, s, "liked", "", "", 50) // an explicit 👍 survives the undo
	one := 1
	if err := s.SetLabel(ctx, liked, 0, &one); err != nil {
		t.Fatal(err)
	}
	move(liked, "new", "skipped", "не мій профіль")
	move(liked, "skipped", "new", "")
	if l, origin := lastLabel(t, s, liked); l.Int64 != 1 || !l.Valid || origin != "label" {
		t.Fatalf("explicit answer lost: %+v %s", l, origin)
	}
}

func TestRepeatedMoveRecordsNothing(t *testing.T) {
	s, _ := setup(t)
	id := addCard(t, s, "double click", "", "", 50)
	for range 2 {
		if err := s.MoveStatus(ctx, id, "new", "applying", ""); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM status_events WHERE opportunity_id = ?`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d events (%v), want 1", n, err)
	}
}

func TestUndoTellsAnswersFromStatuses(t *testing.T) {
	s, _ := setup(t)
	for _, c := range []struct {
		origin, note string
		keep         bool
	}{
		{"backfill", "interested", false}, // comes from an old status
		{"backfill", "good_pick: x", true},
		{"status", "new later", true}, // "#id пізніше": show it again
		{"review", "", true},
	} {
		id := addCard(t, s, c.origin+c.note, "", "", 50)
		one := 1
		if err := s.addLabel(ctx, s.DB, id, 0, &one, c.origin, c.note); err != nil {
			t.Fatal(err)
		}
		for _, m := range [][2]string{{"new", "applying"}, {"applying", "new"}} {
			if err := s.MoveStatus(ctx, id, m[0], m[1], ""); err != nil {
				t.Fatal(err)
			}
		}
		if l, _ := lastLabel(t, s, id); l.Valid != c.keep {
			t.Errorf("%s %q: label %+v, keep = %v", c.origin, c.note, l, c.keep)
		}
	}
}

func TestSkipOverAnotherSkip(t *testing.T) {
	s, _ := setup(t)
	id := addCard(t, s, "card", "", "", 50)
	if err := s.SetStatus(ctx, id, "skipped", "source: closed"); err != nil {
		t.Fatal(err)
	}
	if err := s.MoveStatus(ctx, id, "new", "skipped", "не мій профіль"); !errors.Is(err, ErrStatusChanged) {
		t.Fatalf("his reason was dropped silently: %v", err)
	}
	if err := s.MoveStatus(ctx, id, "new", "skipped", "source: closed"); err != nil {
		t.Fatalf("the same skip twice: %v", err)
	}
}

// A card can be linked to several posts, also to a wrong one: the picture must fit the title.
func TestCardPictureIsFromTheRightPost(t *testing.T) {
	s, _ := setup(t)
	id := addCard(t, s, "Hackathon by SDO", "", "", 50) // raw item 4 is about it, 5 is about lunch
	link := func(raw, w, h int) {
		t.Helper()
		if _, err := s.DB.Exec(`INSERT INTO opportunity_sources (opportunity_id, raw_item_id) VALUES (?, ?)`, id, raw); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`INSERT INTO raw_images (raw_item_id, key, data, width, height, updated_at) VALUES (?, 'k', 'x', ?, ?, '')`, raw, w, h); err != nil {
			t.Fatal(err)
		}
	}
	card := func() Card {
		t.Helper()
		c, err := s.Cards(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c[0]
	}
	if c := card(); c.ImageID != 0 {
		t.Fatalf("no posts, but picture %d", c.ImageID)
	}
	link(5, 960, 200)
	if c := card(); c.ImageID != 5 || !c.ImageOdd {
		t.Fatalf("the only picture: %d odd=%v", c.ImageID, c.ImageOdd)
	}
	link(4, 960, 540)
	if c := card(); c.ImageID != 4 || c.ImageOdd {
		t.Fatalf("picture of post %d odd=%v, want 4", c.ImageID, c.ImageOdd)
	}
}

// 👎 is an answer: 21 of 39 "new" cards on the first board were already rejected this way.
func TestRejectedByLabelIsNotNew(t *testing.T) {
	s, _ := setup(t)
	id := addCard(t, s, "Card", s.now().AddDate(0, 0, 5).Format(dateLayout), "", 80)
	shown := func() [2]int {
		t.Helper()
		b, err := s.Board(ctx)
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.Deadlines(ctx, 30)
		if err != nil {
			t.Fatal(err)
		}
		if top, err := s.Top(ctx, 10, 0, false); err != nil || len(top) != len(b) {
			t.Fatalf("/top shows %d cards, the board %d (%v)", len(top), len(b), err)
		}
		return [2]int{len(b), len(d)}
	}
	label := func(v *int) {
		t.Helper()
		if err := s.SetLabel(ctx, id, 0, v); err != nil {
			t.Fatal(err)
		}
	}
	no, yes := 0, 1
	yesCard, gone := [2]int{1, 1}, [2]int{}
	for i, x := range []struct {
		v    *int
		want [2]int
	}{{&yes, yesCard}, {&no, gone}, {nil, yesCard}, {&no, gone}} {
		label(x.v)
		if got := shown(); got != x.want {
			t.Fatalf("step %d: %v, want %v", i, got, x.want)
		}
	}
	if found, err := s.Search(ctx, "card", 5); err != nil || len(found) != 1 {
		t.Fatalf("search: %d, %v", len(found), err)
	}
	// He changed his mind: the status is newer than 👎.
	if err := s.MoveStatus(ctx, id, "new", "interested", ""); err != nil {
		t.Fatal(err)
	}
	if got := shown(); got != yesCard {
		t.Fatalf("interested after 👎: %v", got)
	}
}
