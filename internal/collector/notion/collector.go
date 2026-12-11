// Package notion collects items from a public Notion site (notion.site), page by page.
package notion

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/ganfay/opportunity-radar/internal/collector"
)

// Target is one SDO sub-page we watch.
type Target struct {
	Name       string
	PageID     string
	ExpectRows bool // page holds a database; 0 rows = alert
}

// ParseTargets reads "Name=page-id;Other=page-id:rows" (RADAR_NOTION_PAGES).
func ParseTargets(s string) ([]Target, error) {
	var out []Target
	for _, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, id, ok := strings.Cut(part, "=")
		name, id = strings.TrimSpace(name), strings.TrimSpace(id)
		if !ok || name == "" || id == "" {
			return nil, fmt.Errorf("notion pages: %q is not Name=page-id", part)
		}
		t := Target{Name: name, PageID: id}
		if base, ok := strings.CutSuffix(id, ":rows"); ok {
			t.PageID, t.ExpectRows = base, true
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("notion pages: none set")
	}
	return out, nil
}

type Collector struct {
	Client  *Client
	Targets []Target
	Log     func(format string, args ...any)
}

// New watches the given pages of a public Notion site (e.g. https://name.notion.site).
func New(site string, targets []Target) *Collector {
	return &Collector{Client: NewClient(site), Targets: targets, Log: func(string, ...any) {}}
}

func (c *Collector) Name() string { return "notion" }

func (c *Collector) Collect(ctx context.Context, prior collector.Prior) (collector.Result, error) {
	res := collector.Result{Counts: map[string]int{}, Snapshot: true}
	for _, t := range c.Targets {
		if err := c.collectTarget(ctx, t, prior, &res); err != nil {
			return res, fmt.Errorf("%s: %w", t.Name, err)
		}
	}
	return res, nil
}

func (c *Collector) collectTarget(ctx context.Context, t Target, prior collector.Prior, res *collector.Result) error {
	page, err := c.Client.LoadPage(ctx, t.PageID)
	if err != nil {
		return err
	}
	lines, dbs := page.render()

	sections := splitSections(t.Name, lines)
	res.Counts[t.Name+"/sections"] = len(sections)
	for _, s := range sections {
		url := c.pageURL(t.PageID)
		if s.ID != "intro" {
			url += "#" + strings.ReplaceAll(s.ID, "-", "")
		}
		res.Items = append(res.Items, collector.Item{
			ExternalID: "section:" + t.PageID + ":" + s.ID,
			Kind:       "notion_section",
			Parent:     t.Name,
			URL:        url,
			Title:      s.Title,
			Body:       strings.Join(s.Lines, "\n"),
			Meta:       map[string]any{"page": t.Name},
		})
	}

	if t.ExpectRows {
		res.Counts[t.Name+"/rows"] = 0
	}
	for _, db := range dbs {
		n, err := c.collectDatabase(ctx, t, page.SpaceID, db, prior, res)
		if err != nil {
			return err
		}
		res.Counts[t.Name+"/rows"] += n
	}
	c.Log("notion: %s — %d sections, %d databases", t.Name, len(sections), len(dbs))
	return nil
}

func (c *Collector) collectDatabase(ctx context.Context, t Target, spaceID string, db dbRef, prior collector.Prior, res *collector.Result) (int, error) {
	rows, coll, err := c.Client.QueryCollection(ctx, spaceID, db.CollectionID, db.ViewID)
	if err != nil {
		return 0, err
	}
	fetched := 0
	for _, row := range rows {
		meta := rowMeta(row, coll)
		meta["database"] = coll.Title()
		id := "row:" + row.ID
		version := strconv.FormatInt(row.LastEditedTime, 10)

		// The row body (full description) costs one request, so fetch it only
		// when the row is new or edited, and never for closed positions.
		body := ""
		if pv, pbody, ok := prior.Lookup(id); ok && pv == version {
			body = pbody
		} else if !isClosed(meta) {
			body, err = c.rowBody(ctx, row.ID)
			if err != nil {
				return 0, fmt.Errorf("row %s: %w", row.ID, err)
			}
			fetched++
		}
		res.Items = append(res.Items, collector.Item{
			ExternalID: id,
			Kind:       "notion_row",
			Parent:     t.Name,
			URL:        c.pageURL(row.ID),
			Title:      strings.TrimSpace(row.Title().Text),
			Body:       body,
			Meta:       meta,
			Version:    version,
		})
	}
	c.Log("notion: %s / %s — %d rows, %d bodies fetched", t.Name, coll.Title(), len(rows), fetched)
	return len(rows), nil
}

func (c *Collector) rowBody(ctx context.Context, rowID string) (string, error) {
	page, err := c.Client.LoadPage(ctx, rowID)
	if err != nil {
		return "", err
	}
	lines, _ := page.render()
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Text
	}
	return strings.Join(out, "\n"), nil
}

// rowMeta turns database properties into {"Deadline": "2026-11-27", "Program": [...], ...}.
func rowMeta(row *Block, coll *Collection) map[string]any {
	meta := map[string]any{}
	var links []string
	for propID, raw := range row.Properties {
		if propID == "title" {
			continue
		}
		name, typ := propID, ""
		if coll != nil {
			if sp, ok := coll.Schema[propID]; ok {
				name, typ = sp.Name, sp.Type
			}
		}
		rt := parseRichText(raw)
		links = append(links, rt.Links...)
		switch typ {
		case "date":
			if len(rt.Dates) > 0 {
				meta[name] = rt.Dates[0].Start
				if rt.Dates[0].End != "" {
					meta[name+" end"] = rt.Dates[0].End
				}
			}
		case "multi_select":
			var vals []string
			for _, v := range strings.Split(rt.Text, ",") {
				if v = strings.TrimSpace(v); v != "" {
					vals = append(vals, v)
				}
			}
			meta[name] = vals
		default:
			if v := strings.TrimSpace(rt.Text); v != "" {
				meta[name] = v
			}
		}
	}
	if len(links) > 0 {
		meta["links"] = links
	}
	return meta
}

func isClosed(meta map[string]any) bool {
	s, _ := meta["Status"].(string)
	return strings.EqualFold(s, "closed")
}

func (c *Collector) pageURL(id string) string {
	return c.Client.BaseURL + "/" + strings.ReplaceAll(id, "-", "")
}
