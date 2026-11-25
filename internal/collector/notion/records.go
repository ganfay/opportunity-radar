package notion

import (
	"encoding/json"
	"strings"
)

// Notion wraps records as {"value": {...}} or, in newer responses,
// {"value": {"value": {...}, "role": "reader"}}. envelope handles both.
type envelope struct {
	Value json.RawMessage `json:"value"`
}

func unwrap(raw json.RawMessage, dst interface{ valid() bool }) bool {
	var inner struct {
		Value json.RawMessage `json:"value"`
		Role  string          `json:"role"`
	}
	if json.Unmarshal(raw, &inner) == nil && len(inner.Value) > 0 && inner.Value[0] == '{' {
		if json.Unmarshal(inner.Value, dst) == nil && dst.valid() {
			return true
		}
	}
	return json.Unmarshal(raw, dst) == nil && dst.valid()
}

type Block struct {
	ID             string                     `json:"id"`
	Type           string                     `json:"type"`
	Alive          *bool                      `json:"alive"`
	Content        []string                   `json:"content"`
	Properties     map[string]json.RawMessage `json:"properties"`
	CollectionID   string                     `json:"collection_id"`
	ViewIDs        []string                   `json:"view_ids"`
	LastEditedTime int64                      `json:"last_edited_time"`
}

func (b *Block) valid() bool { return b.ID != "" }
func (b *Block) alive() bool { return b.Alive == nil || *b.Alive }

// Title is the plain text of the block's main text property.
func (b *Block) Title() RichText { return parseRichText(b.Properties["title"]) }

type Collection struct {
	ID     string                    `json:"id"`
	Name   json.RawMessage           `json:"name"`
	Schema map[string]SchemaProperty `json:"schema"`
}

type SchemaProperty struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

func (c *Collection) valid() bool { return c.ID != "" }
func (c *Collection) Title() string {
	if c == nil {
		return ""
	}
	return parseRichText(c.Name).Text
}

func decodeBlocks(m map[string]envelope) map[string]*Block {
	out := make(map[string]*Block, len(m))
	for id, e := range m {
		b := &Block{}
		if unwrap(e.Value, b) {
			out[id] = b
		}
	}
	return out
}

func decodeCollections(m map[string]envelope) map[string]*Collection {
	out := make(map[string]*Collection, len(m))
	for id, e := range m {
		c := &Collection{}
		if unwrap(e.Value, c) {
			out[id] = c
		}
	}
	return out
}

// Page is a page with all its blocks loaded.
type Page struct {
	ID          string
	SpaceID     string
	Blocks      map[string]*Block // nil value = known to be unavailable
	Collections map[string]*Collection
}

func (p *Page) addBlocks(m map[string]envelope) {
	for id, b := range decodeBlocks(m) {
		p.Blocks[id] = b
	}
}

func (p *Page) addCollections(m map[string]envelope) {
	if p.Collections == nil {
		p.Collections = map[string]*Collection{}
	}
	for id, c := range decodeCollections(m) {
		p.Collections[id] = c
	}
}

// missing lists block ids reachable from the page root but not loaded yet.
// It does not descend into child pages or databases: those are separate items.
func (p *Page) missing() []string {
	var out []string
	visited := map[string]bool{}
	var walk func(id string, root bool)
	walk = func(id string, root bool) {
		if visited[id] {
			return
		}
		visited[id] = true
		b, known := p.Blocks[id]
		if !known {
			out = append(out, id)
			return
		}
		if b == nil || (!root && isContainerPage(b.Type)) {
			return
		}
		for _, c := range b.Content {
			walk(c, false)
		}
	}
	walk(p.ID, true)
	return out
}

func isContainerPage(t string) bool {
	return t == "page" || t == "collection_view" || t == "collection_view_page"
}

// RichText is Notion's [[text, [annotations]], ...] flattened.
type RichText struct {
	Text  string
	Links []string
	Dates []Date
}

type Date struct {
	Start string `json:"start_date"`
	End   string `json:"end_date,omitempty"`
}

func parseRichText(raw json.RawMessage) RichText {
	var rt RichText
	if len(raw) == 0 {
		return rt
	}
	var segs []json.RawMessage
	if json.Unmarshal(raw, &segs) != nil {
		var s string // collection names are sometimes a plain string
		if json.Unmarshal(raw, &s) == nil {
			rt.Text = s
		}
		return rt
	}
	var sb strings.Builder
	for _, seg := range segs {
		var parts []json.RawMessage
		if json.Unmarshal(seg, &parts) != nil || len(parts) == 0 {
			continue
		}
		var text string
		_ = json.Unmarshal(parts[0], &text)
		replaced := false
		if len(parts) > 1 {
			var anns [][]json.RawMessage
			_ = json.Unmarshal(parts[1], &anns)
			for _, a := range anns {
				if len(a) < 2 {
					continue
				}
				var kind string
				_ = json.Unmarshal(a[0], &kind)
				switch kind {
				case "a": // link
					var u string
					if json.Unmarshal(a[1], &u) == nil && u != "" {
						rt.Links = append(rt.Links, u)
					}
				case "d": // inline date, text is the "‣" placeholder
					var d Date
					if json.Unmarshal(a[1], &d) == nil && d.Start != "" {
						rt.Dates = append(rt.Dates, d)
						if text == "‣" {
							text, replaced = d.Start, true
							if d.End != "" {
								text += " → " + d.End
							}
						}
					}
				case "u", "p", "s": // user / page / space mention
					if text == "‣" && !replaced {
						text, replaced = "@mention", true
					}
				}
			}
		}
		sb.WriteString(text)
	}
	rt.Text = sb.String()
	return rt
}
