package notion

import "strings"

// line is one rendered block in reading order.
type line struct {
	BlockID string
	Type    string
	Text    string
}

// dbRef is a database embedded in a page.
type dbRef struct {
	CollectionID string
	ViewID       string
}

const maxRenderDepth = 64

// render walks the page tree in reading order and turns blocks into
// markdown-ish lines. Child pages become one line; databases are returned
// separately so the collector can query their rows.
func (p *Page) render() (lines []line, dbs []dbRef) {
	// seen + level guard: the recordMap comes from the network; a cyclic or very deep
	// block graph must not overflow the stack (a fatal error skips the loud-failure alert)
	seen := map[string]bool{}
	level := 0
	var walk func(id string, depth int, root bool)
	walk = func(id string, depth int, root bool) {
		b := p.Blocks[id]
		if b == nil || !b.alive() || seen[id] || level >= maxRenderDepth {
			return
		}
		seen[id] = true
		level++
		defer func() { level-- }()
		if !root {
			switch b.Type {
			case "collection_view", "collection_view_page":
				if b.CollectionID != "" && len(b.ViewIDs) > 0 {
					dbs = append(dbs, dbRef{b.CollectionID, b.ViewIDs[0]})
				}
				return
			case "page":
				lines = append(lines, line{b.ID, b.Type, indent(depth) + "[page] " + b.Title().Text})
				return
			}
		}
		if text, ok := renderBlock(b); ok && !root {
			lines = append(lines, line{b.ID, b.Type, indent(depth) + text})
		}
		childDepth := depth
		switch b.Type {
		case "bulleted_list", "numbered_list", "to_do", "toggle", "quote", "callout":
			childDepth++
		}
		for _, c := range b.Content {
			walk(c, childDepth, false)
		}
	}
	walk(p.ID, 0, true)
	return lines, dbs
}

func indent(depth int) string { return strings.Repeat("  ", depth) }

// renderBlock returns the text of a block; ok=false for pure layout blocks.
func renderBlock(b *Block) (string, bool) {
	rt := b.Title()
	t := strings.TrimSpace(rt.Text)
	withLinks := func(s string) string {
		for _, l := range rt.Links {
			if !strings.Contains(s, l) {
				s += " <" + l + ">"
			}
		}
		return s
	}
	switch b.Type {
	case "header":
		return "# " + t, true
	case "sub_header":
		return "## " + t, true
	case "sub_sub_header":
		return "### " + t, true
	case "bulleted_list":
		return withLinks("- " + t), true
	case "numbered_list":
		return withLinks("1. " + t), true
	case "to_do":
		return withLinks("- [ ] " + t), true
	case "toggle":
		return withLinks("▸ " + t), true
	case "quote":
		return withLinks("> " + t), true
	case "text", "callout":
		if t == "" {
			return "", false
		}
		return withLinks(t), true
	case "file", "pdf", "image", "video":
		if t == "" {
			return "", false
		}
		return "[" + b.Type + ": " + t + "]", true
	case "bookmark", "embed":
		link := parseRichText(b.Properties["link"]).Text
		if link == "" {
			link = t
		}
		return "[link] " + link, link != ""
	case "code":
		return "```\n" + rt.Text + "\n```", t != ""
	}
	return "", false
}

// section is a chunk of a free-text page that starts at a header.
type section struct {
	ID    string // header block id, or "intro"
	Title string
	Lines []string
}

// splitSections cuts a page at header/sub_header blocks: on SDO pages each
// such section is one topic (one program, one rule set), which is the right
// size for diffing and later for one opportunity card.
func splitSections(pageTitle string, lines []line) []section {
	cur := section{ID: "intro", Title: pageTitle}
	var out []section
	flush := func() {
		if len(cur.Lines) > 0 {
			out = append(out, cur)
		}
	}
	for _, l := range lines {
		if l.Type == "header" || l.Type == "sub_header" {
			flush()
			title := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l.Text), "#"))
			cur = section{ID: l.BlockID, Title: title}
		}
		cur.Lines = append(cur.Lines, l.Text)
	}
	flush()
	return out
}
