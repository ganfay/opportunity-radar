package gmail

import (
	"encoding/base64"
	"strings"
	"testing"
)

func enc(s string) string { return base64.URLEncoding.EncodeToString([]byte(s)) }

func TestToItemPrefersPlainAndKeepsLinks(t *testing.T) {
	m := message{ID: "m1", ThreadID: "t1", InternalDate: "1764806400000"}
	m.Payload.MimeType = "multipart/alternative"
	m.Payload.Headers = append(m.Payload.Headers, struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}{"Subject", "Educational grants 2026-2027"})
	m.Payload.Parts = []part{{MimeType: "text/html"}}
	m.Payload.Parts[0].Body.Data = enc(`<p>Реєстрація до <b>20.12</b>:</p><a href="https://forms.gle/x">форма</a><style>p{}</style>`)
	it := toItem(m)
	if it.Title != "Educational grants 2026-2027" || it.Kind != "gmail_message" {
		t.Fatalf("item = %+v", it)
	}
	if !strings.Contains(it.Body, "20.12") || !strings.Contains(it.Body, "https://forms.gle/x") || strings.Contains(it.Body, "<") {
		t.Fatalf("body = %q", it.Body)
	}
	m.Payload.Parts = append(m.Payload.Parts, part{MimeType: "text/plain"})
	m.Payload.Parts[1].Body.Data = enc("plain wins")
	if got := toItem(m).Body; got != "plain wins" {
		t.Fatalf("plain body = %q", got)
	}
}
