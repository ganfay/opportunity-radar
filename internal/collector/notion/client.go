package notion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to the internal JSON API that public notion.site pages use.
// It is unofficial: if Notion changes it, the 0-items alert fires.
type Client struct {
	BaseURL   string // e.g. https://example.notion.site
	HTTP      *http.Client
	MinGap    time.Duration // politeness: Cloudflare blocks bursts
	UserAgent string        // Cloudflare blocks the default Go/Python agents
	last      time.Time
}

func NewClient(baseURL string) *Client {
	return &Client{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		HTTP:      &http.Client{Timeout: 30 * time.Second},
		MinGap:    350 * time.Millisecond,
		UserAgent: "opportunity-radar/0.1 (personal student tool)",
	}
}

var errBlocked = errors.New("blocked by Cloudflare (HTTP 403 HTML page)")

// post sends one API call with rate limiting and up to 3 retries on 429/5xx/network errors.
func (c *Client) post(ctx context.Context, endpoint string, req, resp any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, time.Duration(1<<(attempt-1))*time.Second); err != nil {
				return err
			}
		}
		if err := sleep(ctx, time.Until(c.last.Add(c.MinGap))); err != nil {
			return err
		}
		c.last = time.Now()

		r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/v3/"+endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("User-Agent", c.UserAgent)
		res, err := c.HTTP.Do(r)
		if err != nil {
			lastErr = err
			continue
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 50<<20))
		res.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		switch {
		case res.StatusCode == http.StatusOK:
			if err := json.Unmarshal(data, resp); err != nil {
				return fmt.Errorf("%s: decode: %w", endpoint, err)
			}
			return nil
		case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
			lastErr = fmt.Errorf("%s: HTTP %d", endpoint, res.StatusCode)
			continue
		case res.StatusCode == http.StatusForbidden && bytes.Contains(data, []byte("Cloudflare")):
			return fmt.Errorf("%s: %w", endpoint, errBlocked)
		default:
			return fmt.Errorf("%s: HTTP %d: %.200s", endpoint, res.StatusCode, data)
		}
	}
	return fmt.Errorf("%s: giving up: %w", endpoint, lastErr)
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type recordMap struct {
	Block      map[string]envelope `json:"block"`
	Collection map[string]envelope `json:"collection"`
}

type cursor struct {
	Stack json.RawMessage `json:"stack"`
}

// LoadPage loads every block of a page (following pagination), then fetches
// blocks that are referenced but missing (e.g. children of collapsed toggles).
func (c *Client) LoadPage(ctx context.Context, pageID string) (*Page, error) {
	p := &Page{ID: pageID, Blocks: map[string]*Block{}}
	cur := cursor{Stack: json.RawMessage(`[]`)}
	for i := 0; i < 50; i++ {
		var resp struct {
			RecordMap recordMap `json:"recordMap"`
			Cursors   []cursor  `json:"cursors"`
			SpaceID   string    `json:"spaceId"`
		}
		err := c.post(ctx, "loadCachedPageChunkV2", map[string]any{
			"page": map[string]string{"id": pageID}, "limit": 100, "cursor": cur, "verticalColumns": false,
		}, &resp)
		if err != nil {
			return nil, err
		}
		if resp.SpaceID != "" {
			p.SpaceID = resp.SpaceID
		}
		p.addBlocks(resp.RecordMap.Block)
		p.addCollections(resp.RecordMap.Collection)
		if len(resp.Cursors) == 0 || isEmptyStack(resp.Cursors[0].Stack) {
			break
		}
		cur = cursor{Stack: resp.Cursors[0].Stack}
	}
	if _, ok := p.Blocks[pageID]; !ok {
		return nil, fmt.Errorf("page %s: root block not returned", pageID)
	}
	for round := 0; round < 6; round++ {
		missing := p.missing()
		if len(missing) == 0 {
			break
		}
		if err := c.syncBlocks(ctx, p, missing); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func isEmptyStack(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "[]" || s == "null"
}

func (c *Client) syncBlocks(ctx context.Context, p *Page, ids []string) error {
	for start := 0; start < len(ids); start += 100 {
		end := min(start+100, len(ids))
		reqs := make([]map[string]any, 0, end-start)
		for _, id := range ids[start:end] {
			reqs = append(reqs, map[string]any{
				"pointer": map[string]string{"table": "block", "id": id, "spaceId": p.SpaceID},
				"version": -1,
			})
		}
		var resp struct {
			RecordMap recordMap `json:"recordMap"`
		}
		if err := c.post(ctx, "syncRecordValuesMain", map[string]any{"requests": reqs}, &resp); err != nil {
			return err
		}
		p.addBlocks(resp.RecordMap.Block)
		for _, id := range ids[start:end] {
			if _, ok := p.Blocks[id]; !ok {
				p.Blocks[id] = nil // mark as unavailable so we don't ask again
			}
		}
	}
	return nil
}

// QueryCollection returns the rows of a Notion database (all of them, via one big limit).
func (c *Client) QueryCollection(ctx context.Context, spaceID, collectionID, viewID string) (rows []*Block, coll *Collection, err error) {
	var resp struct {
		Result struct {
			ReducerResults struct {
				Group struct {
					BlockIDs []string `json:"blockIds"`
					HasMore  bool     `json:"hasMore"`
				} `json:"collection_group_results"`
			} `json:"reducerResults"`
		} `json:"result"`
		RecordMap recordMap `json:"recordMap"`
	}
	err = c.post(ctx, "queryCollection", map[string]any{
		"collection":     map[string]string{"id": collectionID, "spaceId": spaceID},
		"collectionView": map[string]string{"id": viewID, "spaceId": spaceID},
		"loader": map[string]any{
			"type":         "reducer",
			"reducers":     map[string]any{"collection_group_results": map[string]any{"type": "results", "limit": 1000}},
			"searchQuery":  "",
			"userTimeZone": "Europe/Kyiv",
		},
	}, &resp)
	if err != nil {
		return nil, nil, err
	}
	g := resp.Result.ReducerResults.Group
	if g.HasMore {
		return nil, nil, fmt.Errorf("collection %s has more than 1000 rows; add paging", collectionID)
	}
	blocks := decodeBlocks(resp.RecordMap.Block)
	for _, id := range g.BlockIDs {
		if b := blocks[id]; b != nil && b.alive() {
			rows = append(rows, b)
		}
	}
	colls := decodeCollections(resp.RecordMap.Collection)
	return rows, colls[collectionID], nil
}
