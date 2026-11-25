package slack

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ganfay/opportunity-radar/internal/secrets"
)

const testToken = "xoxc-TEST-TOKEN-123"

type noPrior struct{}

func (noPrior) Lookup(string) (string, string, bool) { return "", "", false }

// fakeSlack serves canned responses and records every method called.
func fakeSlack(t *testing.T, authOK bool) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		mu.Lock()
		calls = append(calls, method)
		mu.Unlock()
		r.ParseForm()
		if r.PostForm.Get("token") != testToken || r.Header.Get("Cookie") != "d=xoxd-COOKIE" {
			t.Errorf("%s: token/cookie not sent", method)
		}
		var out any
		switch {
		case !authOK:
			out = map[string]any{"ok": false, "error": "invalid_auth"}
		case method == "auth.test":
			out = map[string]any{"ok": true, "url": "https://myteam.slack.com/", "user": "tester"}
		case method == "conversations.list":
			out = map[string]any{"ok": true, "channels": []map[string]any{
				{"id": "C1", "name": "channel-a", "is_member": true},
			}}
		case method == "conversations.history":
			out = map[string]any{"ok": true, "has_more": false, "messages": []map[string]any{
				{"type": "message", "ts": "1795000000.000100", "user": "U1",
					"text": "*Go internship* at <https://acme.example/jobs|ACME>, ask <@U2> &amp; apply by Dec 1 <!channel>"},
				{"type": "message", "subtype": "channel_join", "ts": "1795000001.000100", "user": "U3", "text": "joined"},
			}}
		case method == "users.info":
			name := map[string]string{"U1": "Career Center", "U2": "Lidiia"}[r.PostForm.Get("user")]
			out = map[string]any{"ok": true, "user": map[string]any{"profile": map[string]any{"real_name": name}}}
		default:
			out = map[string]any{"ok": false, "error": "unknown_method"}
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func testCollector(srv *httptest.Server, channels ...string) *Collector {
	cl := NewClient("myteam", mustSecret(testToken), mustSecret("xoxd-COOKIE"))
	cl.BaseURL = srv.URL + "/api/"
	cl.MinGap = 0
	return &Collector{
		Client: cl, Workspace: "myteam", Channels: channels,
		Lookback: 14 * 24 * time.Hour, Now: time.Now, Log: func(string, ...any) {},
	}
}

func mustSecret(v string) secrets.Secret {
	// secrets.Secret has no public constructor on purpose; load through the file API.
	dir, _ := mkTemp()
	p := dir + "/s.env"
	writeFile(p, "K="+v+"\n")
	s, err := secrets.Load(p)
	if err != nil {
		panic(err)
	}
	sec, _ := s.Get("K")
	return sec
}

func TestCollectReadsMessagesReadOnly(t *testing.T) {
	srv, calls := fakeSlack(t, true)
	c := testCollector(srv, "channel-a", "#ghost-channel")
	res, err := c.Collect(context.Background(), noPrior{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("want 1 item (join skipped), got %d", len(res.Items))
	}
	it := res.Items[0]
	wantBody := "From: Career Center\n*Go internship* at ACME (https://acme.example/jobs), ask @Lidiia & apply by Dec 1 @channel"
	if it.Body != wantBody {
		t.Fatalf("body:\n%q\nwant\n%q", it.Body, wantBody)
	}
	if it.Title != "Go internship* at ACME (https://acme.example/jobs), ask @Lidiia & apply by Dec 1 @channel" &&
		!strings.HasPrefix(it.Title, "Go internship") {
		t.Fatalf("title = %q", it.Title)
	}
	if it.URL != "https://myteam.slack.com/archives/C1/p1795000000000100" {
		t.Fatalf("url = %s", it.URL)
	}
	if links, _ := it.Meta["links"].([]string); len(links) != 1 || links[0] != "https://acme.example/jobs" {
		t.Fatalf("links = %v", it.Meta["links"])
	}
	if res.Snapshot {
		t.Fatal("slack is incremental, must not be a snapshot")
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "ghost-channel") {
		t.Fatalf("warnings = %v", res.Warnings)
	}
	for _, m := range *calls {
		if !readOnlyMethods[m] {
			t.Fatalf("called non-read-only method %s", m)
		}
	}
}

func TestDeadSessionIsErrAuthWithoutLeak(t *testing.T) {
	srv, _ := fakeSlack(t, false)
	_, err := testCollector(srv, "channel-a").Collect(context.Background(), noPrior{})
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "xoxd-COOKIE") {
		t.Fatal("secret leaked into error")
	}
}

func TestAllowlistBlocksWrites(t *testing.T) {
	srv, calls := fakeSlack(t, true)
	c := testCollector(srv)
	for _, m := range []string{"conversations.mark", "chat.postMessage", "reactions.add"} {
		if err := c.Client.call(context.Background(), m, nil, &struct{}{}); err == nil {
			t.Fatalf("%s must be refused", m)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("refused methods must not reach the network: %v", *calls)
	}
}

func TestUnchangedMessageReusesBody(t *testing.T) {
	srv, calls := fakeSlack(t, true)
	c := testCollector(srv, "channel-a")
	prior := fixedPrior{"C1:1795000000.000100": {"1795000000.000100", "stored body"}}
	res, err := c.Collect(context.Background(), prior)
	if err != nil {
		t.Fatal(err)
	}
	if res.Items[0].Body != "stored body" {
		t.Fatalf("body = %q", res.Items[0].Body)
	}
	for _, m := range *calls {
		if m == "users.info" {
			t.Fatal("unchanged message must not resolve users again")
		}
	}
}

type fixedPrior map[string][2]string

func (p fixedPrior) Lookup(id string) (string, string, bool) {
	v, ok := p[id]
	return v[0], v[1], ok
}
