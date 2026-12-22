package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"
	"github.com/ganfay/opportunity-radar/internal/picture"
	"github.com/ganfay/opportunity-radar/internal/store"
)

// saveImages downloads the pictures the store does not have yet. Pictures are a nice
// extra: a failure is logged, but it never makes the run unhealthy.
func saveImages(ctx context.Context, st *store.Store, c collector.Collector, items []collector.Item) {
	f, ok := c.(collector.ImageFetcher)
	if !ok {
		return
	}
	want, err := st.WantedImages(ctx, c.Name(), items)
	if err != nil {
		fmt.Fprintln(os.Stderr, "images:", err)
		return
	}
	type result struct {
		w             store.WantedImage
		data          []byte
		width, height int
		err           error
	}
	jobs, results := make(chan store.WantedImage), make(chan result)
	var workers sync.WaitGroup
	for range 4 { // a few at a time: quick, but still polite to the source
		workers.Go(func() {
			for w := range jobs {
				r := result{w: w}
				if r.data, r.err = f.FetchImage(ctx, w.Image); r.err == nil {
					r.data, r.width, r.height, r.err = picture.Shrink(r.data)
				}
				results <- r
			}
		})
	}
	go func() {
		defer close(results)
		defer workers.Wait()
		defer close(jobs)
		for _, w := range want {
			select {
			case jobs <- w:
			case <-ctx.Done():
				return
			}
		}
	}()
	saved, failed := 0, 0
	for r := range results {
		if ctx.Err() != nil {
			continue // stopped by the user: not a failed attempt
		}
		if r.err != nil {
			fmt.Fprintf(os.Stderr, "images: %s: %v\n", r.w.Image.Key, r.err)
			r.data = nil
			failed++
		} else {
			saved++
		}
		if err := st.SaveImage(ctx, r.w.RawItemID, r.w.Image.Key, r.data, r.width, r.height); err != nil {
			fmt.Fprintln(os.Stderr, "images:", err)
		}
	}
	if len(want) > 0 {
		fmt.Printf("%s images: saved %d, failed %d\n", c.Name(), saved, failed)
	}
}

// imagesCmd reads older Slack posts again, only for their pictures: no new items are
// stored, so the AI gets no extra work.
func imagesCmd(ctx context.Context, st *store.Store, args []string, logf func(string, ...any)) error {
	fs := flag.NewFlagSet("images", flag.ContinueOnError)
	days := fs.Int("days", 60, "how far back")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *days < 1 || *days > 365 {
		return usage()
	}
	c, err := newSlack(logf)
	if err != nil {
		return err
	}
	c.Lookback = time.Duration(*days) * 24 * time.Hour
	prior, err := st.Prior(ctx, c.Name())
	if err != nil {
		return err
	}
	items, err := c.KnownPictures(ctx, prior)
	if err != nil {
		return err
	}
	saveImages(ctx, st, c, items)
	return nil
}
