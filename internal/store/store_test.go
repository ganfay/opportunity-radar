package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"
)

func item(id, body string) collector.Item {
	return collector.Item{ExternalID: id, Kind: "notion_row", Title: id, Body: body, Meta: map[string]any{"k": "v"}, Version: "1"}
}

func TestSaveRunDiff(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	run := func(alerts []string, runErr error, items ...collector.Item) RunStats {
		t.Helper()
		st, err := s.SaveRun(ctx, "notion", time.Now(), collector.Result{Items: items, Snapshot: true}, alerts, runErr)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond) // timestamps have 1s resolution
		return st
	}

	st := run(nil, nil, item("a", "x"), item("b", "y"))
	if st.New != 2 || st.Changed != 0 {
		t.Fatalf("first run: %+v", st)
	}

	// version-only change is not a content change
	a := item("a", "x")
	a.Version = "2"
	st = run(nil, nil, a, item("b", "y2"))
	if st.New != 0 || st.Changed != 1 || st.Gone != 0 {
		t.Fatalf("second run: %+v", st)
	}

	// broken run must not mark anything gone
	st = run([]string{"0 items"}, errors.New("boom"))
	if st.Gone != 0 {
		t.Fatalf("unhealthy run marked %d gone", st.Gone)
	}

	// healthy run without "b" marks it gone
	st = run(nil, nil, a)
	if st.Gone != 1 {
		t.Fatalf("expected b gone: %+v", st)
	}

	p, err := s.Prior(ctx, "notion")
	if err != nil {
		t.Fatal(err)
	}
	if v, body, ok := p.Lookup("a"); !ok || v != "2" || body != "x" {
		t.Fatalf("prior a = %q %q %v", v, body, ok)
	}

	var runs, okRuns int
	s.DB().QueryRow(`SELECT COUNT(*), SUM(ok) FROM runs`).Scan(&runs, &okRuns)
	if runs != 4 || okRuns != 3 {
		t.Fatalf("runs=%d ok=%d", runs, okRuns)
	}
}

func TestStatusConstraints(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := now()
	if _, err := s.DB().Exec(`INSERT INTO opportunities (title, type, created_at, updated_at) VALUES ('x','job',?,?)`, ts, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO status_events (opportunity_id, status, created_at) VALUES (1,'skipped',?)`, ts); err == nil {
		t.Fatal("skip without reason must fail")
	}
	if _, err := s.DB().Exec(`INSERT INTO opportunities (title, type, created_at, updated_at) VALUES ('x','party',?,?)`, ts, ts); err == nil {
		t.Fatal("unknown type must fail")
	}
}

// The bot, the collector and the web board write to one file from different processes.
func TestTwoProcessesWriteAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	errs := make(chan error, 2)
	for i := range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		go func() {
			for n := range 60 {
				tx, err := s.db.Begin() // read first, then write: the pattern that failed with SQLITE_BUSY
				if err != nil {
					errs <- err
					return
				}
				var c int
				err = tx.QueryRow(`SELECT COUNT(*) FROM kv`).Scan(&c)
				if err == nil {
					_, err = tx.Exec(`INSERT INTO kv (key, value) VALUES (?, 'x')`, fmt.Sprintf("%d-%d", i, n))
				}
				if err == nil {
					err = tx.Commit()
				}
				if err != nil {
					tx.Rollback()
					errs <- err
					return
				}
			}
			errs <- nil
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}
