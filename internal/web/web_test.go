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
		for _, req := range [][2]string{{"GET", "/"}, {"GET", "/mine"}, {"GET", "/deadlines"}, {"GET", "/cards/1"}, {"GET", "/images/1"}, {"POST", path}} {
			res := s.do(req[0], req[1], url.Values{"from": {"new"}, "status": {"applied"}}, c)
			if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/login") || strings.Contains(body(res), "Secret") {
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
		l.take(strconv.Itoa(i), maxFails)
	}
	if len(l.tries) > maxClients {
		t.Fatalf("%d addresses remembered", len(l.tries))
	}
	if !l.take("owner", maxFails) {
		t.Fatal("a flood of addresses locks everyone else out")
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
		if got, _ := clientKey(r, c.trust); got != c.want {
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
	if res := move("new", "applying", "", "deadlines"); res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/deadlines?moved=") {
		t.Fatalf("move: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if res := move("new", "applied", "", "https://evil.example"); res.Header.Get("Location") != "/?changed="+strconv.FormatInt(id, 10) {
		t.Fatalf("old tab: %q", res.Header.Get("Location"))
	}
	if res := move("applying", "skipped", "", ""); res.Header.Get("Location") != "/?error=reason" {
		t.Fatalf("skip without a reason: %q", res.Header.Get("Location"))
	}
	if got := s.status(id); got != "applying" {
		t.Fatalf("status %q, want applying", got)
	}
	if res := move("applying", "skipped", "нема часу", ""); res.StatusCode != http.StatusSeeOther || s.status(id) != "skipped" {
		t.Fatalf("skip: %d, status %q", res.StatusCode, s.status(id))
	}
	for _, p := range []string{"/cards/x/status", "/cards/999/status"} {
		if res := s.do("POST", p, url.Values{"from": {"new"}, "status": {"applied"}}, c); res.Header.Get("Location") != "/?error=bad" {
			t.Errorf("%s: %q", p, res.Header.Get("Location"))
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
	for _, p := range []string{"/", "/deadlines", "/cards/1", "/cards/1?moved=1&was=applied"} {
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

func TestNotice(t *testing.T) {
	s := newSite(t)
	id := strconv.FormatInt(s.card("Moved card", ""), 10)
	c := s.login()
	get := func(path string) string { return body(s.do("GET", path, nil, c)) }
	res := s.do("POST", "/cards/"+id+"/status", url.Values{"from": {"new"}, "status": {"skipped"}, "reason": {"інше"}}, c)
	b := get(res.Header.Get("Location"))
	if !strings.Contains(b, "«Moved card»: Не підходить.") || !strings.Contains(b, `value="new">Повернути`) {
		t.Fatal("no notice with undo after a skip")
	}
	s.do("POST", "/cards/"+id+"/status", url.Values{"from": {"skipped"}, "status": {"new"}}, c)
	if n, _ := strconv.ParseInt(id, 10, 64); s.status(n) != "new" {
		t.Fatal("undo did not work")
	}
	if b := get("/deadlines?changed=" + id); !strings.Contains(b, "в іншому місці") {
		t.Error("no notice about a changed card")
	}
	for _, q := range []string{"?moved=999", "?moved=x", "?moved=" + id + "&was=<b>", "?error=<b>", "?was=new"} {
		if b := get("/" + q); strings.Contains(b, "Повернути") || strings.Contains(b, "<b>") {
			t.Errorf("%s: unexpected notice", q)
		}
	}
}

func TestNetworkLimit(t *testing.T) {
	now := time.Now()
	l := &limiter{tries: map[string][]time.Time{}, now: func() time.Time { return now }}
	r := httptest.NewRequest("POST", "/login", nil)
	passed := 0
	for i := range 100 {
		r.RemoteAddr = "[2001:db8:1:" + strconv.FormatInt(int64(i), 16) + "::1]:5"
		client, network := clientKey(r, false)
		if l.take(client, maxFails) && l.take(network, maxNetwork) {
			passed++
		}
	}
	if passed != maxNetwork {
		t.Fatalf("%d tries from one /48, want %d", passed, maxNetwork)
	}
}

// When the server is busy checking passwords, a login gets an answer soon and loses no try.
func TestBusyLoginDoesNotCount(t *testing.T) {
	st := newSite(t)
	s, err := newServer(Config{Service: st.svc, PasswordHash: testHash, Log: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	if st.h, err = s.handler(); err != nil {
		t.Fatal(err)
	}
	s.hashing <- struct{}{}
	res := st.do("POST", "/login", url.Values{"password": {password}}, nil)
	<-s.hashing
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("busy: %d", res.StatusCode)
	}
	for _, ts := range s.limiter.tries {
		if len(ts) != 0 {
			t.Fatal("the try was counted")
		}
	}
}

func TestPicture(t *testing.T) {
	s := newSite(t)
	id := s.card("With a picture", "")
	c := s.login()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.svc.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range []int{7, 8} { // 8 belongs to no card
		exec(`INSERT INTO raw_items (id, source, external_id, kind, content_hash, first_seen_at, last_seen_at, last_changed_at)
			VALUES (?, 'slack', ?, 'slack_message', 'h', '', '', '')`, raw, strconv.Itoa(raw))
		exec(`INSERT INTO raw_images (raw_item_id, key, data, updated_at) VALUES (?, 'F1', 'jpeg bytes', '')`, raw)
	}
	exec(`INSERT INTO opportunity_sources (opportunity_id, raw_item_id) VALUES (?, 7)`, id)

	if b := body(s.do("GET", "/deadlines", nil, c)); !strings.Contains(b, `src="/images/7"`) {
		t.Error("the card does not show its picture")
	}
	res := s.do("GET", "/images/7", nil, c)
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/jpeg" || body(res) != "jpeg bytes" ||
		!strings.HasPrefix(res.Header.Get("Cache-Control"), "private") {
		t.Errorf("picture: %d %v", res.StatusCode, res.Header)
	}
	for _, p := range []string{"/images/8", "/images/99", "/images/x"} {
		if res := s.do("GET", p, nil, c); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
}

func TestDue(t *testing.T) {
	n := func(d int) *int { return &d }
	for _, c := range []struct {
		left   *int
		status string
		want   string
	}{
		{n(-1), "applying", "дедлайн минув"}, {n(0), "new", "сьогодні"}, {n(1), "new", "завтра"},
		{n(2), "new", "ще 2 дні"}, {n(5), "new", "ще 5 днів"}, {n(12), "new", "ще 12 днів"},
		{n(40), "new", "до 5 січня"}, {n(-9), "applied", "до 5 січня"},
	} {
		if got := due(opps.Card{Deadline: "2027-01-05", DaysLeft: c.left, Status: c.status}); got != c.want {
			t.Errorf("%d: %q, want %q", *c.left, got, c.want)
		}
	}
	if days(21) != "21 день" || days(111) != "111 днів" || days(22) != "22 дні" {
		t.Error(days(21), days(111), days(22))
	}
}

func TestGoingThroughNewCards(t *testing.T) {
	s := newSite(t)
	var id [3]string // the page shows the newest first
	for i := range id {
		id[2-i] = strconv.FormatInt(s.card("Card "+strconv.Itoa(2-i), ""), 10)
	}
	c := s.login()
	get := func(path string) string { return body(s.do("GET", path, nil, c)) }
	if !strings.Contains(get("/"), `href="/cards/`+id[0]+`?from=new"`) {
		t.Fatal("the list does not say where the card was opened from")
	}
	b := get("/cards/" + id[1] + "?from=new")
	for _, want := range []string{`class="back" href="/"`, "2 з 3", `class="prev" href="/cards/` + id[0] + `?from=new"`, `class="next" href="/cards/` + id[2] + `?from=new"`} {
		if !strings.Contains(b, want) {
			t.Errorf("no %s", want)
		}
	}
	answer := func(card, from, to, list string) string {
		return s.do("POST", "/cards/"+card+"/status", url.Values{"from": {from}, "status": {to}, "page": {"card"}, "list": {list}, "q": {"a b"}}, c).Header.Get("Location")
	}
	if got, want := answer(id[1], "new", "interested", "new"), "/cards/"+id[2]+"?from=new&moved="+id[1]+"&was=new"; got != want {
		t.Fatalf("after an answer: %s, want %s", got, want)
	}
	if !strings.Contains(get("/cards/"+id[2]+"?from=new&moved="+id[1]+"&was=new"), "«Card 1»: Цікаво.") {
		t.Error("the next card does not show what happened to the previous one")
	}
	if got, want := answer(id[1], "interested", "new", "new"), "/cards/"+id[1]+"?from=new&moved="+id[1]+"&was=interested"; got != want {
		t.Fatalf("undo: %s, want %s", got, want)
	}
	if got, want := answer(id[2], "new", "applying", "new"), "/?moved="+id[2]+"&was=new"; got != want {
		t.Fatalf("after the last card: %s, want %s", got, want)
	}
	if got, want := answer(id[2], "applying", "applied", "search"), "/cards/"+id[2]+"?from=search&moved="+id[2]+"&q=a+b&was=applying"; got != want {
		t.Fatalf("from search: %s, want %s", got, want)
	}
	for _, q := range []string{"", "?from=https://evil.example", "?from=mine"} { // unknown list = where the card lives
		if b := get("/cards/" + id[2] + q); !strings.Contains(b, `class="back" href="/mine"`) {
			t.Errorf("%q: no way back", q)
		}
	}
}

func TestSearchPage(t *testing.T) {
	s := newSite(t)
	s.card("Стажування у Банку", "")
	gone := s.card("Грант для молоді", "")
	if err := s.svc.SetStatus(context.Background(), gone, "skipped", "інше"); err != nil {
		t.Fatal(err)
	}
	c := s.login()
	get := func(q string) string { return body(s.do("GET", "/search?"+url.Values{"q": {q}}.Encode(), nil, c)) }
	if b := get("ГРАНТ молоді"); !strings.Contains(b, "Грант для молоді") || strings.Contains(b, "Банку") || !strings.Contains(b, "Не підходить") {
		t.Error("search must ignore letter case and find skipped cards")
	}
	for _, q := range []string{"", "   ", "немає такого", `"><script>`, strings.Repeat("ї", 300), "%", "\xff"} {
		if b := get(q); strings.Contains(b, "<article") || strings.Contains(b, `"><script>`) {
			t.Errorf("%.20q: unexpected result", q)
		}
	}
}
