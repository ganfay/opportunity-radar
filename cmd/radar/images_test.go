package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"
	"github.com/ganfay/opportunity-radar/internal/store"
)

type fakeSource struct {
	calls atomic.Int32
	fetch func(ctx context.Context, key string) ([]byte, error)
}

func (*fakeSource) Name() string { return "slack" }
func (*fakeSource) Collect(context.Context, collector.Prior) (collector.Result, error) {
	return collector.Result{}, nil
}
func (f *fakeSource) FetchImage(ctx context.Context, img collector.Image) ([]byte, error) {
	f.calls.Add(1)
	return f.fetch(ctx, img.Key)
}

func TestSaveImages(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var items []collector.Item
	for _, k := range []string{"ok", "down", "gone", "html"} {
		items = append(items, collector.Item{ExternalID: k, Kind: "slack_message", Image: &collector.Image{Key: k}})
	}
	if _, err := st.SaveRun(ctx, "slack", time.Now(), collector.Result{Items: items}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var good bytes.Buffer
	if err := png.Encode(&good, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	stored := func() (n int) {
		t.Helper()
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM raw_images WHERE data IS NOT NULL`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A host that hangs: the run ends at the limit and nothing is held against the files.
	src := &fakeSource{fetch: func(ctx context.Context, _ string) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }}
	start := time.Now()
	saveImages(ctx, st, src, items, 50*time.Millisecond)
	if d := time.Since(start); d > 2*time.Second || stored() != 0 {
		t.Fatalf("hanging host: %s, stored %d", d, stored())
	}

	down := true
	src = &fakeSource{fetch: func(_ context.Context, key string) ([]byte, error) {
		switch {
		case key == "gone":
			return nil, collector.ErrImageGone
		case key == "html":
			return []byte("<html>"), nil
		case key == "down" && down:
			return nil, errors.New("HTTP 503")
		}
		return good.Bytes(), nil
	}}
	for range 5 {
		saveImages(ctx, st, src, items, time.Minute)
	}
	if n := src.calls.Load(); n != 1+1+1+5 || stored() != 1 { // only the 503 is tried in every run
		t.Fatalf("%d downloads, stored %d", n, stored())
	}
	down = false
	saveImages(ctx, st, src, items, time.Minute)
	if stored() != 2 {
		t.Fatal("the picture did not come after the host was back")
	}
}
