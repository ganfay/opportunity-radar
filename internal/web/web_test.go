package web

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/store"
)

const password = "correct horse battery"

var testHash = func() string {
	h, err := HashPassword(password)
	if err != nil {
		panic(err)
	}
	return h
}()

type site struct {
	t   *testing.T
	h   http.Handler
	svc *opps.Service
	now time.Time
}

func newSite(t *testing.T) *site {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &site{t: t, now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	now := func() time.Time { return s.now }
	s.svc = &opps.Service{DB: st.DB(), Now: now}
	s.h, err = New(Config{Service: s.svc, PasswordHash: testHash, Now: now, Log: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *site) card(title, link string) int64 {
	s.t.Helper()
	r, err := s.svc.DB.Exec(`INSERT INTO opportunities (title, type, link, deadline, fit_score, created_at, updated_at)
		VALUES (?, 'event', ?, '2026-12-05', 50, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z')`, title, link)
	if err != nil {
		s.t.Fatal(err)
	}
	id, _ := r.LastInsertId()
	return id
}

func (s *site) do(method, path string, form url.Values, cookie *http.Cookie, headers ...string) *http.Response {
	s.t.Helper()
	r := httptest.NewRequest(method, "https://radar.example"+path, strings.NewReader(form.Encode()))
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, r)
	return w.Result()
}

func (s *site) login() *http.Cookie {
	s.t.Helper()
	res := s.do("POST", "/login", url.Values{"password": {password}}, nil)
	if res.StatusCode != http.StatusSeeOther || len(res.Cookies()) != 1 {
		s.t.Fatalf("login: %d, cookies %v", res.StatusCode, res.Cookies())
	}
	return res.Cookies()[0]
}

func body(res *http.Response) string {
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func (s *site) status(id int64) string {
	s.t.Helper()
	c, err := s.svc.Cards(context.Background(), id)
	if err != nil || len(c) != 1 {
		s.t.Fatalf("card %d: %v %v", id, c, err)
	}
	return c[0].Status
}

func TestNothingWithoutLogin(t *testing.T) {
	s := newSite(t)
	id := s.card("Secret card", "")
	path := "/cards/" + strconv.FormatInt(id, 10) + "/status"
	for _, c := range []*http.Cookie{nil, {Name: cookieName, Value: "guess"}, {Name: cookieName, Value: ""}} {
		for _, req := range [][2]string{{"GET", "/"}, {"GET", "/deadlines"}, {"POST", path}} {
			res := s.do(req[0], req[1], url.Values{"from": {"new"}, "status": {"applied"}}, c)
			if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/login" || strings.Contains(body(res), "Secret") {
				t.Errorf("%v: %d %q", req, res.StatusCode, res.Header.Get("Location"))
			}
		}
	}
	if s.status(id) != "new" {
		t.Error("the status changed without login")
	}
}

func TestSession(t *testing.T) {
	s := newSite(t)
	c := s.login()
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie flags: %+v", c)
	}
	other := s.login()
	if res := s.do("GET", "/", nil, c); res.StatusCode != 200 {
		t.Fatalf("board: %d", res.StatusCode)
	}
	s.do("POST", "/logout", nil, c)
	if res := s.do("GET", "/", nil, c); res.StatusCode != http.StatusSeeOther {
		t.Error("the session works after logout")
	}
	s.now = s.now.Add(sessionLife + time.Second)
	if res := s.do("GET", "/", nil, other); res.StatusCode != http.StatusSeeOther {
		t.Error("the session never expires")
	}
}

func TestLoginLimit(t *testing.T) {
	s := newSite(t)
	try := func(p string) int { return s.do("POST", "/login", url.Values{"password": {p}}, nil).StatusCode }
	for i := range maxFails {
		if code := try("wrong"); code != http.StatusUnauthorized {
			t.Fatalf("try %d: %d", i, code)
		}
	}
	if code := try(password); code != http.StatusTooManyRequests {
		t.Fatalf("after %d wrong tries: %d", maxFails, code)
	}
	s.now = s.now.Add(failWindow + time.Second)
	if code := try(password); code != http.StatusSeeOther {
		t.Fatalf("after the wait: %d", code)
	}
}

func TestLimiterMemory(t *testing.T) {
	now := time.Now()
	l := &limiter{tries: map[string][]time.Time{}, now: func() time.Time { return now }}
	for i := range maxClients + 100 {
		l.take(strconv.Itoa(i))
	}
	if len(l.tries) > maxClients {
		t.Fatalf("%d addresses remembered", len(l.tries))
	}
	now = now.Add(failWindow + time.Second)
	if !l.take("fresh") {
		t.Fatal("old addresses were not forgotten")
	}
}

func TestClientKey(t *testing.T) {
	for _, c := range []struct {
		remote, fwd string
		trust       bool
		want        string
	}{
		{"1.2.3.4:5", "9.9.9.9", false, "1.2.3.4"},
		{"127.0.0.1:5", "9.9.9.9, 1.2.3.4", true, "1.2.3.4"}, // the first entry is the client's own claim
		{"127.0.0.1:5", "", true, "127.0.0.1"},
		{"[2001:db8:1:2:3::4]:5", "", false, "2001:db8:1:2::/64"},
		{"[::ffff:1.2.3.4]:5", "", false, "1.2.3.4"},
		{"127.0.0.1:5", "junk", true, "unknown"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.fwd != "" {
			r.Header.Set("X-Forwarded-For", c.fwd)
		}
		if got := clientKey(r, c.trust); got != c.want {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}

func TestStatusChange(t *testing.T) {
	s := newSite(t)
	id := s.card("Card", "")
	c := s.login()
	path := "/cards/" + strconv.FormatInt(id, 10) + "/status"
	move := func(from, to, reason, page string) *http.Response {
		return s.do("POST", path, url.Values{"from": {from}, "status": {to}, "reason": {reason}, "page": {page}}, c)
	}
	if res := move("new", "applying", "", "deadlines"); res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/deadlines" {
		t.Fatalf("move: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if res := move("new", "applied", "", "https://evil.example"); res.StatusCode != http.StatusConflict {
		t.Fatalf("old tab: %d, want 409", res.StatusCode)
	}
	if res := move("applying", "skipped", "", ""); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("skip without a reason: %d", res.StatusCode)
	}
	if got := s.status(id); got != "applying" {
		t.Fatalf("status %q, want applying", got)
	}
	if res := move("applying", "skipped", "нема часу", ""); res.StatusCode != http.StatusSeeOther || s.status(id) != "skipped" {
		t.Fatalf("skip: %d, status %q", res.StatusCode, s.status(id))
	}
	for _, p := range []string{"/cards/x/status", "/cards/999/status"} {
		if res := s.do("POST", p, url.Values{"from": {"new"}, "status": {"applied"}}, c); res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
}

func TestCrossSiteRequestIsRefused(t *testing.T) {
	s := newSite(t)
	id := s.card("Card", "")
	c := s.login()
	form := url.Values{"from": {"new"}, "status": {"applied"}}
	path := "/cards/" + strconv.FormatInt(id, 10) + "/status"
	for _, h := range [][]string{{"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"}, {"Origin", "https://evil.example"}} {
		if res := s.do("POST", path, form, c, h...); res.StatusCode != http.StatusForbidden {
			t.Errorf("%v: %d, want 403", h, res.StatusCode)
		}
	}
	if s.status(id) != "new" {
		t.Error("another site changed a status")
	}
	if res := s.do("POST", path, form, c, "Sec-Fetch-Site", "same-origin"); res.StatusCode != http.StatusSeeOther {
		t.Errorf("own page: %d", res.StatusCode)
	}
}

// Card texts come from Slack, mail and an LLM: they must stay text.
func TestCardTextIsEscaped(t *testing.T) {
	s := newSite(t)
	s.card(`<script>alert(1)</script>"onmouseover="x`, "javascript:alert(2)")
	c := s.login()
	for _, p := range []string{"/", "/deadlines"} {
		res := s.do("GET", p, nil, c)
		b := body(res)
		if strings.Contains(b, "<script>alert") || strings.Contains(b, "javascript:") || !strings.Contains(b, "&lt;script&gt;") {
			t.Errorf("%s: raw card text in the page", p)
		}
		if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
			t.Errorf("%s: CSP %q", p, csp)
		}
	}
}

func TestBadHashIsRefusedWithoutShowingIt(t *testing.T) {
	for _, h := range []string{"", "plain-password", "pbkdf2-sha256:1:AAAA:BBBB"} {
		_, err := New(Config{PasswordHash: h})
		if err == nil || (h != "" && strings.Contains(err.Error(), h)) {
			t.Errorf("%q: %v", h, err)
		}
	}
	if _, err := HashPassword("short"); err == nil {
		t.Error("a short password was accepted")
	}
}
