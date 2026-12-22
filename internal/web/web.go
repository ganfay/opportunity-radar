// Package web is the browser board of the radar: cards by status and a deadline list.
//
// One user, one password. The page works without JavaScript (forms); board.js only adds
// drag and drop. It changes card statuses and nothing else: calendar events and
// reminders stay with the Telegram bot.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ganfay/opportunity-radar/internal/opps"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const deadlineDays = 30

// Config of the server. PasswordHash comes from HashPassword.
type Config struct {
	Service      *opps.Service
	PasswordHash string
	TrustProxy   bool // take the client address from X-Forwarded-For (only behind our own proxy)
	Now          func() time.Time
	Log          *log.Logger
}

type server struct {
	svc        *opps.Service
	hash       passwordHash
	hashing    chan struct{} // one password check at a time: it is slow on purpose
	sessions   *sessions
	limiter    *limiter
	trustProxy bool
	warnProxy  sync.Once
	tmpl       *template.Template
	log        *log.Logger
}

// New returns the HTTP handler of the site.
func New(c Config) (http.Handler, error) {
	s, err := newServer(c)
	if err != nil {
		return nil, err
	}
	return s.handler()
}

func newServer(c Config) (*server, error) {
	h, err := parseHash(c.PasswordHash)
	if err != nil {
		return nil, err
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = log.Default()
	}
	tmpl, err := template.New("").Funcs(template.FuncMap{
		"day": day, "left": left, "urgent": urgent, "open": isOpen, "moves": movesFor, "status": statusLabel,
		"card": func(c opps.Card, page string) cardMenu { return cardMenu{c, page} },
	}).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	s := &server{
		svc: c.Service, hash: h, hashing: make(chan struct{}, 1), trustProxy: c.TrustProxy, tmpl: tmpl, log: c.Log,
		sessions: &sessions{exp: map[[32]byte]time.Time{}, now: c.Now},
		limiter:  &limiter{tries: map[string][]time.Time{}, now: c.Now},
	}
	return s, nil
}

func (s *server) handler() (http.Handler, error) {
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	mux.Handle("GET /{$}", s.private(s.board))
	mux.Handle("GET /deadlines", s.private(s.deadlines))
	mux.Handle("POST /cards/{id}/status", s.private(s.setStatus))
	// Refuses state-changing requests that a browser sends from another site.
	return secure(http.NewCrossOriginProtection().Handler(mux)), nil
}

// Serve runs the site until ctx is done.
func Serve(ctx context.Context, addr string, h http.Handler) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(stop)
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; "+
			"form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		next.ServeHTTP(w, r)
	})
}

// ---------- login ----------

func (s *server) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	return err == nil && s.sessions.valid(c.Value)
}

func (s *server) private(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.loggedIn(r) {
			to := "/login"
			if r.Method == http.MethodPost {
				to = "/login?expired=1"
			}
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		h(w, r)
	})
}

type loginView struct{ Error string }

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.loggedIn(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	var v loginView
	if r.URL.Query().Has("expired") {
		v.Error = "Сесія закінчилась, зміну не збережено. Увійди ще раз."
	}
	s.render(w, http.StatusOK, "login", v)
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.render(w, http.StatusBadRequest, "login", loginView{"Не вдалося прочитати форму."})
		return
	}
	client, network := clientKey(r, s.trustProxy)
	if !s.trustProxy && r.Header.Get("X-Forwarded-For") != "" {
		s.warnProxy.Do(func() {
			s.log.Print("web: requests come through a proxy, but -trust-proxy is off: all visitors share one login limit")
		})
	}
	if !s.limiter.take(client, maxFails) || (network != "" && !s.limiter.take(network, maxNetwork)) {
		s.log.Printf("web: login limit reached for %s", client)
		w.Header().Set("Retry-After", strconv.Itoa(int(failWindow.Seconds())))
		s.render(w, http.StatusTooManyRequests, "login", loginView{"Забагато спроб. Спробуй за 15 хвилин."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), hashWait)
	defer cancel()
	select {
	case s.hashing <- struct{}{}:
	case <-ctx.Done(): // many logins at once: do not queue without end
		s.limiter.giveBack(client)
		s.limiter.giveBack(network)
		s.render(w, http.StatusServiceUnavailable, "login", loginView{"Сервер зайнятий. Спробуй ще раз за хвилину."})
		return
	}
	ok := s.hash.matches(r.PostFormValue("password"))
	<-s.hashing
	if !ok {
		s.log.Printf("web: wrong password from %s", client)
		s.render(w, http.StatusUnauthorized, "login", loginView{"Неправильний пароль."})
		return
	}
	s.limiter.clear(client)
	s.limiter.clear(network)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.sessions.create(), Path: "/",
		MaxAge: int(sessionLife.Seconds()), HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.sessions.drop(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ---------- pages ----------

type column struct {
	Title    string
	Statuses []string // card statuses shown here
	Drop     string   // status set by dropping a card here ("" = no drop: the result needs a choice)
	Cards    []opps.Card
}

func columns() []column {
	return []column{
		{Title: "Нове", Statuses: []string{"new", "seen"}, Drop: "new"},
		{Title: "Цікаво", Statuses: []string{"interested"}, Drop: "interested"},
		{Title: "Подаюсь", Statuses: []string{"applying"}, Drop: "applying"},
		{Title: "Подав", Statuses: []string{"applied"}, Drop: "applied"},
		{Title: "Результат", Statuses: []string{"accepted", "rejected"}},
	}
}

type move struct{ Status, Label string }

var allMoves = []move{
	{"new", "Нове"}, {"interested", "Цікаво"}, {"applying", "Подаюсь"}, {"applied", "Подав"},
	{"accepted", "Прийняли"}, {"rejected", "Відмовили"},
}

// movesFor lists where a card can go from its status ("skipped" has its own form).
// An overdue card cannot go back to "new": the board hides new cards with a passed deadline.
func movesFor(c opps.Card) []move {
	return slices.DeleteFunc(slices.Clone(allMoves), func(m move) bool {
		if m.Status == "new" {
			return c.Status == "new" || c.Status == "seen" || (c.DaysLeft != nil && *c.DaysLeft < 0)
		}
		return m.Status == c.Status
	})
}

// cardMenu is the "change status" menu of one card.
type cardMenu struct {
	Card opps.Card
	Page string
}

func statusLabel(status string) string {
	if status == "skipped" {
		return "Не підходить"
	}
	for _, m := range allMoves {
		if m.Status == status || (status == "seen" && m.Status == "new") {
			return m.Label
		}
	}
	return status
}

type pageView struct {
	Page    string // "board" or "deadlines": the active tab, and where forms return to
	Notice  *notice
	Columns []column
	Days    []deadlineDay
	Period  int
}

// notice is the line about the last action. Undo is set when it can be taken back.
type notice struct {
	Text string
	Card opps.Card
	Undo string // status to return to
}

type deadlineDay struct {
	Date  string
	Left  *int
	Cards []opps.Card
}

func (s *server) board(w http.ResponseWriter, r *http.Request) {
	cards, err := s.svc.Board(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	cols := columns()
	for _, c := range cards {
		for i := range cols {
			if slices.Contains(cols[i].Statuses, c.Status) {
				cols[i].Cards = append(cols[i].Cards, c)
			}
		}
	}
	s.render(w, http.StatusOK, "board", pageView{Page: "board", Notice: s.notice(r), Columns: cols})
}

func (s *server) deadlines(w http.ResponseWriter, r *http.Request) {
	cards, err := s.svc.Deadlines(r.Context(), deadlineDays)
	if err != nil {
		s.fail(w, err)
		return
	}
	var days []deadlineDay
	for _, c := range cards {
		if n := len(days); n == 0 || days[n-1].Date != c.Deadline {
			days = append(days, deadlineDay{Date: c.Deadline, Left: c.DaysLeft})
		}
		d := &days[len(days)-1]
		d.Cards = append(d.Cards, c)
	}
	s.render(w, http.StatusOK, "deadlines", pageView{Page: "deadlines", Notice: s.notice(r), Days: days, Period: deadlineDays})
}

// setStatus always answers with a redirect, so reloading the page never repeats the change.
// The result travels in the query: ?moved=ID&was=STATUS, ?changed=ID or ?error=CODE.
func (s *server) setStatus(w http.ResponseWriter, r *http.Request) {
	path := "/"
	back := func(q url.Values) {
		http.Redirect(w, r, path+"?"+q.Encode(), http.StatusSeeOther)
	}
	if err := r.ParseForm(); err != nil {
		back(url.Values{"error": {"bad"}})
		return
	}
	if r.PostFormValue("page") == "deadlines" {
		path = "/deadlines"
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		back(url.Values{"error": {"bad"}})
		return
	}
	from, to, reason := r.PostFormValue("from"), r.PostFormValue("status"), r.PostFormValue("reason")
	if to == "skipped" && strings.TrimSpace(reason) == "" {
		back(url.Values{"error": {"reason"}})
		return
	}
	card := strconv.FormatInt(id, 10)
	err = s.svc.MoveStatus(r.Context(), id, from, to, reason)
	var invalid *opps.ValidationError
	switch {
	case errors.Is(err, opps.ErrStatusChanged):
		back(url.Values{"changed": {card}})
	case errors.As(err, &invalid):
		back(url.Values{"error": {"bad"}})
	case err != nil:
		s.fail(w, err)
	default:
		back(url.Values{"moved": {card}, "was": {from}})
	}
}

// notice builds the line from the query. The query only selects a text: the card and its
// status come from the database.
func (s *server) notice(r *http.Request) *notice {
	q := r.URL.Query()
	switch q.Get("error") {
	case "reason":
		return &notice{Text: "Не збережено: напиши причину, чому не підходить."}
	case "bad":
		return &notice{Text: "Не збережено: неправильний запит. Онови сторінку і спробуй ще раз."}
	}
	key := "moved"
	if q.Has("changed") {
		key = "changed"
	}
	id, err := strconv.ParseInt(q.Get(key), 10, 64)
	if err != nil {
		return nil
	}
	cards, err := s.svc.Cards(r.Context(), id)
	if err != nil || len(cards) == 0 {
		return nil
	}
	c := cards[0]
	if key == "changed" {
		return &notice{Text: fmt.Sprintf("Не збережено: статус картки «%s» уже змінили в іншому місці, тепер він «%s».", c.Title, statusLabel(c.Status))}
	}
	n := &notice{Text: fmt.Sprintf("«%s»: %s.", c.Title, statusLabel(c.Status)), Card: c}
	if was := q.Get("was"); was != c.Status && was != "skipped" && slices.Contains(opps.Statuses, was) {
		n.Undo = was
	}
	return n
}

// render writes the page only when the whole template worked.
func (s *server) render(w http.ResponseWriter, code int, name string, data any) {
	var b bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&b, name, data); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = b.WriteTo(w)
}

func (s *server) fail(w http.ResponseWriter, err error) {
	s.log.Printf("web: %v", err)
	http.Error(w, "Помилка сервера. Деталі в логах.", http.StatusInternalServerError)
}

// ---------- template helpers ----------

var weekdays = [...]string{"нд", "пн", "вт", "ср", "чт", "пт", "сб"}

func day(d string) string {
	t, err := time.Parse(time.DateOnly, d)
	if err != nil {
		return d
	}
	return fmt.Sprintf("%s, %s", t.Format("02.01.2006"), weekdays[t.Weekday()])
}

func left(n *int) string {
	switch {
	case n == nil:
		return ""
	case *n < 0:
		return "минув"
	case *n == 0:
		return "сьогодні"
	case *n == 1:
		return "завтра"
	}
	return fmt.Sprintf("%d дн.", *n)
}

// isOpen: the deadline still matters for this card (nothing is sent yet).
func isOpen(status string) bool {
	return !slices.Contains([]string{"applied", "accepted", "rejected"}, status)
}

func urgent(n *int) bool { return n != nil && *n <= 3 }
