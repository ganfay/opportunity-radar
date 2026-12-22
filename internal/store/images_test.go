package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"
)

func TestImages(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	item := func(id, key string) collector.Item {
		it := collector.Item{ExternalID: id, Kind: "slack_message", Title: id}
		if key != "" {
			it.Image = &collector.Image{Key: key, URL: "u"}
		}
		return it
	}
	if item("a", "k1").Hash() != item("a", "").Hash() {
		t.Fatal("a picture changes the hash: the AI would read every old post again")
	}
	if _, err := s.SaveRun(ctx, "slack", time.Now(), collector.Result{Items: []collector.Item{item("a", "k1"), item("b", "")}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	wanted := func(key string) []WantedImage {
		t.Helper()
		w, err := s.WantedImages(ctx, "slack", []collector.Item{item("a", key), item("b", ""), item("unknown", "k")})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := wanted("k1")
	if len(w) != 1 || w[0].Image.Key != "k1" {
		t.Fatalf("wanted: %+v", w)
	}
	id := w[0].RawItemID
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.MarkBadImage(ctx, id, "k1"))
	if len(wanted("k1")) != 0 || len(wanted("k2")) != 1 {
		t.Fatal("a bad file is skipped, another file is not")
	}
	check(s.SaveImage(ctx, id, "k2", []byte("jpeg"), 1, 1))
	if len(wanted("k2")) != 0 || len(wanted("k3")) != 1 {
		t.Fatal("stored picture: only another file is wanted")
	}
	check(s.MarkBadImage(ctx, id, "k3")) // a bad replacement: the old picture stays, k4 gets its chance
	var data string
	check(s.db.QueryRow(`SELECT data FROM raw_images WHERE raw_item_id = ?`, id).Scan(&data))
	if data != "jpeg" || len(wanted("k3")) != 0 || len(wanted("k4")) != 1 {
		t.Fatalf("after a bad replacement: %q", data)
	}
	check(s.DropRemovedImages(ctx, "slack", []collector.Item{item("a", "k2"), item("b", "")}))
	if len(wanted("k2")) != 0 {
		t.Fatal("dropped a picture that is still there")
	}
	check(s.DropRemovedImages(ctx, "slack", []collector.Item{item("a", "")}))
	if len(wanted("k2")) != 1 {
		t.Fatal("the picture was removed from the post but is still stored")
	}
}

// The bot, the collector and the board can start together after an update.
func TestManyProcessesMigrateAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	old, err := Open(path) // a database from before the last migration
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec(`DROP TABLE raw_images; DELETE FROM schema_migrations WHERE name LIKE '%012_images.sql'`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	errs := make(chan error, 6)
	for range cap(errs) {
		go func() {
			s, err := Open(path)
			if err == nil {
				err = s.Close()
			}
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}
