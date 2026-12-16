package telegram

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestChunksKeepFoldClosed(t *testing.T) {
	line := strings.Repeat("ж", 99) + "\n"
	s := "head\n" + foldOpen + strings.Repeat(line, 100) + "end" + foldClose + "\ntail"
	parts := chunks(s, MaxText)
	if len(parts) < 3 {
		t.Fatalf("%d parts", len(parts))
	}
	for i, p := range parts {
		if strings.Count(p, foldOpen) != strings.Count(p, foldClose) {
			t.Errorf("part %d: fold not balanced", i)
		}
		if n := utf8.RuneCountInString(p); n > 4096 {
			t.Errorf("part %d: %d characters", i, n)
		}
	}
	if got := strings.Count(strings.Join(parts, ""), "ж"); got != 9900 {
		t.Errorf("text lost: %d of 9900", got)
	}
	if got := chunks("short", MaxText); len(got) != 1 || got[0] != "short" {
		t.Errorf("short text: %v", got)
	}
}
