package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/secrets"
	"github.com/ganfay/opportunity-radar/internal/store"
	"github.com/ganfay/opportunity-radar/internal/telegram"
)

// checkHTML applies Telegram's rules: only known tags, all closed in order, no bare < or &.
// A message that breaks them is rejected as a whole (14.12.2026: "fit<15" silently
// stopped the digest and /ml).
func checkHTML(s string) error {
	tag := regexp.MustCompile(`^<(/?)(b|i|code|a|blockquote)((?: href="[^"<>]*"| expandable)?)>`)
	entity := regexp.MustCompile(`^&(lt|gt|amp|quot|#\d+);`)
	var open []string
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			if !entity.MatchString(s[i:]) {
				return fmt.Errorf("bare & at %q", clip(s[i:], 30))
			}
		case '<':
			m := tag.FindStringSubmatch(s[i:])
			if m == nil {
				return fmt.Errorf("bad tag at %q", clip(s[i:], 30))
			}
			if m[1] == "" {
				open = append(open, m[2])
			} else if len(open) == 0 || open[len(open)-1] != m[2] {
				return fmt.Errorf("</%s> closes %v", m[2], open)
			} else {
				open = open[:len(open)-1]
			}
			i += len(m[0]) - 1
		}
	}
	if len(open) > 0 {
		return fmt.Errorf("not closed: %v", open)
	}
	return nil
}

func TestCheckHTML(t *testing.T) {
	for s, ok := range map[string]bool{
		"<b>x</b> fit &lt; 15": true, "<blockquote expandable>a</blockquote>": true,
		"fit<15": false, "fit < 15": false, "<b>x": false, "<b><i>x</b></i>": false, "a & b": false,
	} {
		if err := checkHTML(s); (err == nil) != ok {
			t.Errorf("%q: %v, want ok=%v", s, err, ok)
		}
	}
}

type world struct {
	st  *store.Store
	svc *opps.Service
	ids map[string]int64
}

// newWorld: a radar with one card of every kind, all with nasty characters in the text.
func newWorld(t *testing.T, now time.Time) world {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	w := world{st: st, svc: &opps.Service{DB: st.DB(), Now: func() time.Time { return now }}, ids: map[string]int64{}}
	add := func(name, typ, deadline string, fit int, status string) {
		r, err := st.DB().Exec(`INSERT INTO opportunities (title, org, type, deadline, link, summary, fit_score, fit_reasons, missing, created_at, updated_at)
			VALUES (?, 'R&D <Lab>', ?, NULLIF(?, ''), 'https://x.example/?a=1&b="2"', 'fit<15 & <script>', ?, '["5 < 6 & 7"]', '["<3 роки"]', ?, ?)`,
			name+" <b> & Co", typ, deadline, fit, now.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := r.LastInsertId()
		w.ids[name] = id
		if status != "" {
			if _, err := st.DB().Exec(`INSERT INTO status_events (opportunity_id, status, created_at) VALUES (?, ?, ?)`,
				id, status, now.UTC().Format(time.RFC3339)); err != nil {
				t.Fatal(err)
			}
		}
	}
	day := func(n int) string { return now.AddDate(0, 0, n).Format("2006-01-02") }
	add("strong", "event", day(20), 80, "")
	add("grant", "grant", "", 20, "")
	add("weak", "event", day(20), 30, "")
	add("weaktomorrow", "event", day(1), 30, "")
	add("hidden", "job", day(20), 5, "")
	add("urgent", "event", day(1), 60, "applying")
	add("summer", "internship", day(200), 45, "interested")
	if _, err := st.DB().Exec(`INSERT INTO ml_runs (model_version, n_labels, threshold, metrics, created_at) VALUES
		('v1', 98, 0.1, '{"mode":"rule","model":{"n":10,"recall":1,"precision":0.3},"baseline":{"hide_fit_lt_15":{"recall":1},"digest_fit_ge_40":{"recall":0.5}}}', '2026-12-01T00:00:00Z'),
		('v2', 99, 0.1, '{"mode":"rule","model":{"n":10}}', '2026-12-02T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	return w
}

var (
	monday  = time.Date(2026, 12, 14, 10, 0, 0, 0, time.Local) // ISO week 51
	tuesday = time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
)

func TestEveryMessageIsValidHTML(t *testing.T) {
	ctx := context.Background()
	for _, now := range []time.Time{monday, tuesday} {
		w := newWorld(t, now)
		texts := map[string]string{"help": tgHelp, "ml": tgML(ctx, w.svc), "top": tgTop(ctx, w.svc), "stats": tgStats(ctx, w.svc)}
		for _, evening := range []bool{false, true} {
			d, err := buildDigest(ctx, w.svc, now, evening)
			if err != nil {
				t.Fatal(err)
			}
			texts[fmt.Sprint("digest evening=", evening)] = d.Text
		}
		for name, id := range w.ids {
			cs, err := w.svc.Cards(ctx, id)
			if err != nil || len(cs) != 1 {
				t.Fatal(err)
			}
			texts["card "+name] = cardView(cs[0], "")
		}
		label, _, err := labelScreen(ctx, w.svc, "")
		if err != nil {
			t.Fatal(err)
		}
		texts["label"] = label
		texts["reply"], _ = handleMessage(ctx, w.svc, telegram.Parse("#1 пропуск: 5 < 6 & 7\n#999 цікаво\n#2 а <це> & що?\n/nope<"))
		for name, text := range texts {
			if err := checkHTML(text); err != nil {
				t.Errorf("%s (%s): %v\n%s", name, now.Weekday(), err, text)
			}
		}
	}
}

func TestDigestTiers(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	d, err := buildDigest(ctx, w.svc, tuesday, false)
	if err != nil {
		t.Fatal(err)
	}
	head, fold, ok := strings.Cut(d.Text, "<blockquote expandable>")
	fold, tail, _ := strings.Cut(fold, "</blockquote>")
	if !ok || !strings.Contains(head, "strong") || !strings.Contains(head, "grant") || !strings.Contains(head, "urgent") ||
		strings.Contains(head, "weak") || !strings.Contains(fold, "weak") || !strings.Contains(tail, "hidden") {
		t.Fatalf("morning:\n%s", d.Text)
	}
	if strings.Contains(d.Text, "summer") {
		t.Fatalf("a card for next summer on a Tuesday:\n%s", d.Text)
	}
	if f := ids64(d.Fresh); len(f) != 5 {
		t.Fatalf("fresh = %v, want strong, grant, weak, weaktomorrow, hidden", f)
	}

	// evening: the weak card waits for the morning and is NOT marked shown; the one due tomorrow cannot wait
	e, err := buildDigest(ctx, w.svc, tuesday, true)
	if err != nil {
		t.Fatal(err)
	}
	f := ids64(e.Fresh)
	if !f[w.ids["strong"]] || !f[w.ids["weaktomorrow"]] || f[w.ids["weak"]] || f[w.ids["hidden"]] {
		t.Fatalf("evening fresh = %v", f)
	}

	// nothing new the next day: no "best open" list again, only the urgent card
	if _, err := w.svc.MarkShown(ctx, d.Fresh); err != nil {
		t.Fatal(err)
	}
	again, err := buildDigest(ctx, w.svc, tuesday, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Fresh) != 0 || strings.Contains(again.Text, "strong") || !strings.Contains(again.Text, "urgent") {
		t.Fatalf("second digest repeats itself:\n%s", again.Text)
	}
}

// A strong card he saw but never answered must not pass its deadline in silence.
func TestLastCallOnce(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	id := w.ids["strong"]
	if _, err := w.svc.MarkShown(ctx, []int64{id}); err != nil {
		t.Fatal(err)
	}
	at := tuesday.AddDate(0, 0, 18) // the deadline is in 2 days
	w.svc.Now = func() time.Time { return at }
	d, err := buildDigest(ctx, w.svc, at, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.LastCall) != 1 || d.LastCall[0] != id || d.Urgent == 0 {
		t.Fatalf("last call = %v urgent %d\n%s", d.LastCall, d.Urgent, d.Text)
	}
	if err := checkHTML(d.Text); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.MarkReminded(ctx, id, "2d"); err != nil {
		t.Fatal(err)
	}
	if d, _ = buildDigest(ctx, w.svc, at, true); len(d.LastCall) != 0 {
		t.Fatalf("a last call must come once: %v", d.LastCall)
	}
}

// Who gets a last call: every strong card shown on an earlier day, but only if he was silent.
func TestLastCallOnlyForUnansweredStrongCards(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	if _, err := w.svc.DB.Exec(`UPDATE opportunities SET deadline = '2026-12-17' WHERE id IN (?, ?)`,
		w.ids["grant"], w.ids["strong"]); err != nil {
		t.Fatal(err)
	}
	show := func(name string) {
		if _, err := w.svc.MarkShown(ctx, []int64{w.ids[name]}); err != nil {
			t.Fatal(err)
		}
	}
	w.svc.Now = func() time.Time { return tuesday.AddDate(0, 0, -5) }
	show("grant") // low fit, but a grant is strong
	w.svc.Now = func() time.Time { return tuesday }
	show("strong") // first shown this morning: no second message the same evening
	lastCalls := func() []int64 {
		d, err := buildDigest(ctx, w.svc, tuesday, true)
		if err != nil {
			t.Fatal(err)
		}
		return d.LastCall
	}
	if got := lastCalls(); len(got) != 1 || got[0] != w.ids["grant"] {
		t.Fatalf("last calls = %v, want only the grant %d", got, w.ids["grant"])
	}
	no := 0
	if err := w.svc.SetLabel(ctx, w.ids["grant"], 0, &no); err != nil {
		t.Fatal(err)
	}
	if got := lastCalls(); len(got) != 0 {
		t.Fatalf("a card with a 👎 was answered, got last calls %v", got)
	}
}

// Taps must not fill the chat: cards open in one working message.
func TestOneWorkingMessage(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, tuesday)
	var calls []string
	next := int64(100)
	editFails := false
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		body, _ := io.ReadAll(r.Body)
		var p struct {
			ID int64 `json:"message_id"`
		}
		_ = json.Unmarshal(body, &p)
		if method == "editMessageText" {
			calls = append(calls, fmt.Sprint("edit ", p.ID))
			if editFails {
				fmt.Fprint(rw, `{"ok":false,"description":"Bad Request: message to edit not found"}`)
				return
			}
		} else if method == "deleteMessage" {
			calls = append(calls, fmt.Sprint("delete ", p.ID))
			if editFails {
				fmt.Fprint(rw, `{"ok":false,"description":"Bad Request: message to delete not found"}`)
				return
			}
		} else {
			next++
			calls = append(calls, fmt.Sprint("send ", next))
		}
		fmt.Fprintf(rw, `{"ok":true,"result":{"message_id":%d}}`, next)
	}))
	defer srv.Close()
	c := telegram.New(secrets.Secret{})
	c.BaseURL = srv.URL
	b := &bot{st: w.st, svc: w.svc, tg: c, chatID: 1}
	tap := func(msg int64, name string) {
		t.Helper()
		if _, err := b.tap(ctx, msg, fmt.Sprintf("o:%d", w.ids[name])); err != nil {
			t.Fatal(err)
		}
	}
	tap(50, "strong")  // digest 50: sends 101
	tap(50, "grant")   // edits 101
	tap(50, "summer")  // edits 101
	tap(101, "grant")  // inside the working message: edits 101
	tap(200, "strong") // a newer digest below the working message: a new one replaces it
	editFails = true
	tap(50, "grant") // the student deleted it: send again
	want := "send 101, edit 101, edit 101, edit 101, send 102, delete 101, edit 102, send 103, delete 102"
	if got := strings.Join(calls, ", "); got != want {
		t.Fatalf("calls: %s\nwant:  %s", got, want)
	}
}
