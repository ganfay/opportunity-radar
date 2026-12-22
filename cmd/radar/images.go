package main

import (
	"context"
	"errors"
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
// extra: a failure is logged, but it never makes the run unhealthy, and after `limit` the
// rest waits for the next run. Only files that will never work are not tried again.
func saveImages(ctx context.Context, st *store.Store, c collector.Collector, items []collector.Item, limit time.Duration) {
	f, ok := c.(collector.ImageFetcher)
	if !ok {
		return
	}
	if err := st.DropRemovedImages(ctx, c.Name(), items); err != nil {
		fmt.Fprintln(os.Stderr, "images:", err)
		return
	}
	want, err := st.WantedImages(ctx, c.Name(), items)
	if err != nil {
		fmt.Fprintln(os.Stderr, "images:", err)
		return
	}
	dl, cancel := context.WithTimeout(ctx, limit) // downloads only: what has arrived is still saved
	defer cancel()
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
				if r.data, r.err = f.FetchImage(dl, w.Image); r.err == nil {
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
			case <-dl.Done():
				return
			}
		}
	}()
	saved := 0
	for r := range results {
		if r.err != nil {
			if dl.Err() != nil {
				continue // stopped or out of time: nothing is wrong with the file
			}
			fmt.Fprintf(os.Stderr, "images: %s: %v\n", r.w.Image.Key, r.err)
			if errors.Is(r.err, collector.ErrImageGone) || errors.Is(r.err, picture.ErrNotPicture) {
				if err := st.MarkBadImage(ctx, r.w.RawItemID, r.w.Image.Key); err != nil {
					fmt.Fprintln(os.Stderr, "images:", err)
				}
			}
			continue
		}
		if err := st.SaveImage(ctx, r.w.RawItemID, r.w.Image.Key, r.data, r.width, r.height); err != nil {
			fmt.Fprintln(os.Stderr, "images:", err)
			continue
		}
		saved++
	}
	if len(want) > 0 {
		fmt.Printf("%s images: saved %d of %d\n", c.Name(), saved, len(want))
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
	saveImages(ctx, st, c, items, 30*time.Minute)
	return nil
}
