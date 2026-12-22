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
	save := func(key string, data []byte) {
		t.Helper()
		if err := s.SaveImage(ctx, id, key, data, 1, 1); err != nil {
			t.Fatal(err)
		}
	}
	for range maxImageAttempts {
		if len(wanted("k1")) != 1 {
			t.Fatal("gave up too early")
		}
		save("k1", nil)
	}
	if len(wanted("k1")) != 0 {
		t.Fatal("tries a broken picture forever")
	}
	if len(wanted("k2")) != 1 {
		t.Fatal("a new file must get its own tries")
	}
	save("k2", []byte("jpeg"))
	if len(wanted("k2")) != 0 || len(wanted("k3")) != 1 {
		t.Fatal("stored picture: only another file is wanted")
	}
	save("k3", nil) // the replacement failed: the old picture stays
	var data string
	if err := s.db.QueryRow(`SELECT data FROM raw_images WHERE raw_item_id = ?`, id).Scan(&data); err != nil || data != "jpeg" {
		t.Fatalf("%q %v", data, err)
	}
}
