package slack

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/ganfay/opportunity-radar/internal/collector"
	"github.com/ganfay/opportunity-radar/internal/picture"
)

// fileHost is the only host that gets the session cookie besides the workspace API.
const fileHost = "files.slack.com"

// FetchImage downloads one picture. The URL comes from Slack's answer, but it is checked
// anyway: the cookie must not reach any other host, also not through a redirect.
func (c *Client) FetchImage(ctx context.Context, img collector.Image) ([]byte, error) {
	u, err := url.Parse(img.URL)
	if err != nil || !c.fileURL(u) {
		return nil, fmt.Errorf("slack file %s: unexpected address", img.Key)
	}
	if err := sleep(ctx, c.FileGap); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("slack file %s: build request failed", img.Key)
	}
	req.Header.Set("Cookie", "d="+c.Cookie.Value())
	req.Header.Set("Authorization", "Bearer "+c.Token.Value())
	noRedirect := *c.HTTP
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := noRedirect.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("slack file %s: network error", img.Key)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone {
		return nil, fmt.Errorf("slack file %s: %w", img.Key, collector.ErrImageGone)
	}
	if res.StatusCode != http.StatusOK { // a redirect means "log in"
		return nil, fmt.Errorf("slack file %s: HTTP %d", img.Key, res.StatusCode)
	}
	if t := res.Header.Get("Content-Type"); !strings.HasPrefix(t, "image/") { // a login or error page
		return nil, fmt.Errorf("slack file %s: got %.40q, not a picture", img.Key, t)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, picture.MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("slack file %s: read failed", img.Key)
	}
	return data, nil
}

func (c *Client) fileURL(u *url.URL) bool {
	if c.testFiles != "" {
		return u.Scheme+"://"+u.Host == c.testFiles
	}
	return u.Scheme == "https" && u.Host == fileHost && u.User == nil
}

// FetchImage makes the collector a collector.ImageFetcher.
func (c *Collector) FetchImage(ctx context.Context, img collector.Image) ([]byte, error) {
	return c.Client.FetchImage(ctx, img)
}

// firstPicture is the main picture of a post: the first one, as Slack shows them.
func firstPicture(m Message) *collector.Image {
	for _, f := range m.Files {
		if u := f.picture(); u != "" {
			return &collector.Image{Key: f.ID, URL: u}
		}
	}
	return nil
}

// KnownPictures lists the pictures of posts the store already has, over the whole Lookback.
// It reads only the channel history: no authors, no texts, so it is quick.
func (c *Collector) KnownPictures(ctx context.Context, prior collector.Prior) ([]collector.Item, error) {
	all, err := c.Client.Channels(ctx)
	if err != nil {
		return nil, err
	}
	var out []collector.Item
	for _, ch := range all {
		if !slices.ContainsFunc(c.Channels, func(n string) bool { return strings.TrimPrefix(n, "#") == ch.Name }) {
			continue
		}
		msgs, err := c.Client.History(ctx, ch.ID, c.Now().Add(-c.Lookback))
		if err != nil {
			return nil, fmt.Errorf("#%s: %w", ch.Name, err)
		}
		for _, m := range msgs {
			id := ch.ID + ":" + m.TS
			if _, _, known := prior.Lookup(id); !known {
				continue
			}
			if img := firstPicture(m); img != nil {
				out = append(out, collector.Item{ExternalID: id, Image: img})
			}
		}
	}
	return out, nil
}
