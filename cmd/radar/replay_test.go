package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/store"
)

// TestReplay rebuilds two digests a day over a copy of a real database, to compare
// digest rules on the same history:
//
//	RADAR_REPLAY_DB=copy.db RADAR_REPLAY_OUT=out.json RADAR_REPLAY_FROM=2026-11-27 RADAR_REPLAY_TO=2026-12-16 \
//	  go test ./cmd/radar -run TestReplay
//
// For every slot it takes a fresh copy, deletes what happened later, and marks as shown
// only what this replay itself showed. Limits: a card has today's text, fit and deadline,
// and the taps are the ones made under the old digest.
func TestReplay(t *testing.T) {
	src, out := os.Getenv("RADAR_REPLAY_DB"), os.Getenv("RADAR_REPLAY_OUT")
	if src == "" || out == "" {
		t.Skip("RADAR_REPLAY_DB and RADAR_REPLAY_OUT are not set")
	}
	parse := func(key string) time.Time {
		d, err := time.ParseInLocation("2006-01-02", os.Getenv(key), time.Local)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return d
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	type slot struct {
		At      string  `json:"at"`
		Evening bool    `json:"evening"`
		Sent    bool    `json:"sent"`
		Open    []int64 `json:"open"`   // cards in plain sight
		Folded  []int64 `json:"folded"` // cards inside the fold
		Fresh   []int64 `json:"fresh"`
		Text    string  `json:"text"`
	}
	var slots []slot
	shown, called := map[int64]string{}, map[int64]bool{}
	num := regexp.MustCompile(`<b>#(\d+)</b>`)
	cards := func(s string) []int64 {
		out := []int64{}
		for _, m := range num.FindAllStringSubmatch(s, -1) {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			out = append(out, id)
		}
		return out
	}
	ctx := context.Background()
	dir := t.TempDir()
	for day := parse("RADAR_REPLAY_FROM"); !day.After(parse("RADAR_REPLAY_TO")); day = day.AddDate(0, 0, 1) {
		for _, evening := range []bool{false, true} {
			at := day.Add(10*time.Hour + 30*time.Minute)
			if evening {
				at = day.Add(19*time.Hour + 30*time.Minute)
			}
			path := filepath.Join(dir, at.Format("0102-1504")+".db")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			cut := at.UTC().Format(time.RFC3339)
			for _, q := range []string{
				`DELETE FROM opportunities WHERE created_at > ?`, `DELETE FROM status_events WHERE created_at > ?`,
				`DELETE FROM labels WHERE created_at > ?`, `DELETE FROM reminders WHERE created_at > ?`,
				`UPDATE reminders SET sent_at = NULL WHERE sent_at > ? AND sent_at <> 'cancelled'`,
			} {
				if _, err := st.DB().Exec(q, cut); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.DB().Exec(`DELETE FROM digest_shown; DELETE FROM reminders_sent`); err != nil {
				t.Fatal(err)
			}
			for id := range called {
				if _, err := st.DB().Exec(`INSERT INTO reminders_sent VALUES (?, '2d', 'x')`, id); err != nil {
					t.Fatal(err)
				}
			}
			for id, on := range shown {
				if _, err := st.DB().Exec(`INSERT INTO digest_shown SELECT id, ? FROM opportunities WHERE id = ?`, on, id); err != nil {
					t.Fatal(err)
				}
			}
			svc := &opps.Service{DB: st.DB(), Now: func() time.Time { return at }}
			d, err := buildDigest(ctx, svc, at, evening)
			if err != nil {
				t.Fatal(err)
			}
			s := slot{At: at.Format("2006-01-02 15:04"), Evening: evening, Text: d.Text, Fresh: d.Fresh,
				Sent: !evening || len(d.Fresh) > 0 || d.Urgent > 0}
			if s.Sent {
				head, rest, _ := strings.Cut(d.Text, "<blockquote expandable>")
				fold, tail, _ := strings.Cut(rest, "</blockquote>")
				s.Open, s.Folded = cards(head+tail), cards(fold)
				for _, id := range d.LastCall {
					called[id] = true
				}
				for _, id := range d.Fresh {
					shown[id] = at.Format("2006-01-02")
				}
			}
			slots = append(slots, s)
			st.Close()
			os.Remove(path)
		}
	}
	b, err := json.MarshalIndent(slots, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
