package notion

import (
	"encoding/json"
	"testing"
)

func TestParseRichTextDateAndLink(t *testing.T) {
	raw := json.RawMessage(`[["Apply "],["here",[["a","https://x.example/apply"]]],[" until "],["‣",[["d",{"type":"date","start_date":"2026-11-27"}]]]]`)
	rt := parseRichText(raw)
	if rt.Text != "Apply here until 2026-11-27" {
		t.Fatalf("text = %q", rt.Text)
	}
	if len(rt.Links) != 1 || rt.Links[0] != "https://x.example/apply" {
		t.Fatalf("links = %v", rt.Links)
	}
	if len(rt.Dates) != 1 || rt.Dates[0].Start != "2026-11-27" {
		t.Fatalf("dates = %v", rt.Dates)
	}
}

func TestUnwrapBothEnvelopeShapes(t *testing.T) {
	for _, raw := range []string{
		`{"id":"b1","type":"text"}`,
		`{"value":{"id":"b1","type":"text"},"role":"reader"}`,
	} {
		b := &Block{}
		if !unwrap(json.RawMessage(raw), b) || b.ID != "b1" {
			t.Fatalf("unwrap(%s) = %+v", raw, b)
		}
	}
}

func TestRenderAndSplitSections(t *testing.T) {
	no := false
	p := &Page{ID: "root", Blocks: map[string]*Block{
		"root": {ID: "root", Type: "page", Content: []string{"t0", "h1", "l1", "db", "h2", "x", "dead"}},
		"t0":   {ID: "t0", Type: "text", Properties: props(`[["Intro text"]]`)},
		"h1":   {ID: "h1", Type: "header", Properties: props(`[["Mentorship"]]`)},
		"l1":   {ID: "l1", Type: "bulleted_list", Properties: props(`[["12 meetings"]]`), Content: []string{"l1c"}},
		"l1c":  {ID: "l1c", Type: "text", Properties: props(`[["nested"]]`)},
		"db":   {ID: "db", Type: "collection_view", CollectionID: "c1", ViewIDs: []string{"v1"}},
		"h2":   {ID: "h2", Type: "sub_header", Properties: props(`[["Contacts"]]`)},
		"x":    nil, // unavailable block must not crash
		"dead": {ID: "dead", Type: "text", Alive: &no, Properties: props(`[["deleted"]]`)},
	}}
	lines, dbs := p.render()
	if len(dbs) != 1 || dbs[0] != (dbRef{"c1", "v1"}) {
		t.Fatalf("dbs = %v", dbs)
	}
	secs := splitSections("Page", lines)
	if len(secs) != 3 {
		t.Fatalf("got %d sections: %+v", len(secs), secs)
	}
	if secs[0].ID != "intro" || secs[1].Title != "Mentorship" || secs[2].Title != "Contacts" {
		t.Fatalf("sections = %+v", secs)
	}
	want := []string{"# Mentorship", "- 12 meetings", "  nested"}
	for i, w := range want {
		if secs[1].Lines[i] != w {
			t.Fatalf("line %d = %q, want %q", i, secs[1].Lines[i], w)
		}
	}
}

func TestMissingStopsAtChildPages(t *testing.T) {
	p := &Page{ID: "root", Blocks: map[string]*Block{
		"root":  {ID: "root", Type: "page", Content: []string{"tog", "child"}},
		"tog":   {ID: "tog", Type: "toggle", Content: []string{"hidden"}},
		"child": {ID: "child", Type: "page", Content: []string{"other"}},
	}}
	got := p.missing()
	if len(got) != 1 || got[0] != "hidden" {
		t.Fatalf("missing = %v (must not descend into child pages)", got)
	}
}

func TestRowMeta(t *testing.T) {
	coll := &Collection{ID: "c", Schema: map[string]SchemaProperty{
		"d": {Name: "Deadline", Type: "date"},
		"p": {Name: "Program", Type: "multi_select"},
		"s": {Name: "Status", Type: "status"},
	}}
	row := &Block{ID: "r", Type: "page", Properties: map[string]json.RawMessage{
		"title": json.RawMessage(`[["Go intern"]]`),
		"d":     json.RawMessage(`[["‣",[["d",{"type":"date","start_date":"2026-12-31"}]]]]`),
		"p":     json.RawMessage(`[["IT,AI"]]`),
		"s":     json.RawMessage(`[["Closed"]]`),
	}}
	m := rowMeta(row, coll)
	if m["Deadline"] != "2026-12-31" {
		t.Fatalf("deadline = %v", m["Deadline"])
	}
	if p, _ := m["Program"].([]string); len(p) != 2 || p[1] != "AI" {
		t.Fatalf("program = %v", m["Program"])
	}
	if !isClosed(m) {
		t.Fatal("expected closed")
	}
}

func props(title string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"title": json.RawMessage(title)}
}

func TestParseTargets(t *testing.T) {
	ts, err := ParseTargets(" Можливості=aaa ; Jobs for Students=bbb:rows;")
	if err != nil || len(ts) != 2 || ts[0] != (Target{Name: "Можливості", PageID: "aaa"}) ||
		ts[1] != (Target{Name: "Jobs for Students", PageID: "bbb", ExpectRows: true}) {
		t.Fatalf("got %+v %v", ts, err)
	}
	for _, bad := range []string{"", "no-equals", "=id", "name="} {
		if _, err := ParseTargets(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}
