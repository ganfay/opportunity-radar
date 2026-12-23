// Package web is the browser board of the radar: cards by status and a deadline list.
//
// One user, one password. The page works without JavaScript (forms); app.js only adds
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
		"urgent": urgent, "open": isOpen, "due": due, "longDay": longDay, "when": when,
		"dayNumber": dayNumber, "monthName": monthName, "weekday": weekday,
		"typeName": func(t string) string { return typeNames[t] }, "formatName": func(f string) string { return formatNames[f] },
		"moves": movesFor, "status": statusLabel,
		"card": func(c opps.Card, o origin) cardMenu { return cardMenu{c, "card", o} },
		"in":   func(c opps.Card, v pageView) cardMenu { return cardMenu{c, v.Page, origin{v.Page, v.Query}} },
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
	mux.Handle("GET /{$}", s.private(s.newCards))
	mux.Handle("GET /mine", s.private(s.mine))
	mux.Handle("GET /search", s.private(s.search))
	mux.Handle("GET /cards/{id}", s.private(s.card))
	mux.Handle("GET /images/{id}", s.private(s.image))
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

// zone is a place on the board where a card can be dropped: it sets one status.
type zone struct {
	Status, Label string
	Cards         []opps.Card
}

type column struct {
	Title string
	Zones []zone
}

func columns() []column {
	return []column{
		{"Цікаво", []zone{{Status: "interested"}}},
		{"Подаюсь", []zone{{Status: "applying"}}},
		{"Подав", []zone{{Status: "applied"}}},
		{"Результат", []zone{{Status: "accepted", Label: "Прийняли"}, {Status: "rejected", Label: "Відмовили"}}},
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

// origin is the list a card was opened from: "back", "previous" and "next" follow it.
type origin struct{ From, Query string }

func (o origin) values() url.Values {
	v := url.Values{"from": {o.From}}
	if o.From == "search" {
		v.Set("q", o.Query)
	}
	return v
}

// Path of the list itself.
func (o origin) Path() string {
	if o.From == "search" {
		return "/search?" + url.Values{"q": {o.Query}}.Encode()
	}
	return paths[o.From]
}

func (o origin) Title() string { return listTitles[o.From] }

// Card is the address of a card opened from this list.
func (o origin) Card(id int64) string { return fmt.Sprintf("/cards/%d?%s", id, o.values().Encode()) }

// cardMenu is one card with the place its forms return to.
type cardMenu struct {
	Card   opps.Card
	Page   string
	Origin origin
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
	Page       string // the active tab, and where forms return to
	Notice     *notice
	Best, Rest []opps.Card // new
	Columns    []column    // mine
	Days       []deadlineDay
	Period     int
	Query      string      // search
	Found      []opps.Card // search
	Card       opps.Card   // card
	Step       string
	Steps      []move
	Origin     origin
	Prev, Next int64 // neighbours in the list, 0 = none
	Pos, Total int   // place in the list, 0 = not there any more
}

// paths of the pages by the name forms send; {id} pages are built in setStatus.
var paths = map[string]string{"new": "/", "mine": "/mine", "deadlines": "/deadlines", "search": "/search"}

var listTitles = map[string]string{"new": "Нове", "mine": "Мої", "deadlines": "Дедлайни", "search": "Пошук"}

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

// newLists: strong cards and the weak ones (the same rule as in the digest).
func (s *server) newLists(ctx context.Context) (best, rest []opps.Card, err error) {
	cards, err := s.svc.Board(ctx)
	for _, c := range cards {
		switch {
		case c.Status != "new" && c.Status != "seen":
		case c.Strong():
			best = append(best, c)
		default:
			rest = append(rest, c)
		}
	}
	return best, rest, err
}

func (s *server) newCards(w http.ResponseWriter, r *http.Request) {
	best, rest, err := s.newLists(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, http.StatusOK, "new", pageView{Page: "new", Notice: s.notice(r), Best: best, Rest: rest})
}

func (s *server) mineColumns(ctx context.Context) ([]column, error) {
	cards, err := s.svc.Board(ctx)
	cols := columns()
	for _, c := range cards {
		for i := range cols {
			for j := range cols[i].Zones {
				if z := &cols[i].Zones[j]; z.Status == c.Status {
					z.Cards = append(z.Cards, c)
				}
			}
		}
	}
	return cols, err
}

func (s *server) mine(w http.ResponseWriter, r *http.Request) {
	cols, err := s.mineColumns(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, http.StatusOK, "mine", pageView{Page: "mine", Notice: s.notice(r), Columns: cols})
}

const maxFound = 60

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 200 {
		q = strings.ToValidUTF8(q[:200], "")
	}
	found, err := s.svc.Search(r.Context(), q, maxFound)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, http.StatusOK, "search", pageView{Page: "search", Query: q, Found: found})
}

// ids of the cards of a list, in the order the page shows them.
func (s *server) ids(ctx context.Context, o origin) ([]int64, error) {
	var cards []opps.Card
	var err error
	switch o.From {
	case "new":
		var rest []opps.Card
		cards, rest, err = s.newLists(ctx)
		cards = append(cards, rest...)
	case "mine":
		var cols []column
		cols, err = s.mineColumns(ctx)
		for _, c := range cols {
			for _, z := range c.Zones {
				cards = append(cards, z.Cards...)
			}
		}
	case "deadlines":
		cards, err = s.svc.Deadlines(ctx, deadlineDays)
	case "search":
		cards, err = s.svc.Search(ctx, o.Query, maxFound)
	}
	ids := make([]int64, len(cards))
	for i, c := range cards {
		ids[i] = c.ID
	}
	return ids, err
}

func (s *server) card(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Redirect(w, r, "/?error=bad", http.StatusSeeOther)
		return
	}
	cards, err := s.svc.Cards(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(cards) == 0 {
		http.Redirect(w, r, "/?error=bad", http.StatusSeeOther)
		return
	}
	c := cards[0]
	o := origin{r.URL.Query().Get("from"), r.URL.Query().Get("q")}
	if paths[o.From] == "" { // a direct link: the list where the card lives
		o = origin{From: "mine"}
		if c.Status == "new" || c.Status == "seen" {
			o.From = "new"
		}
	}
	list, err := s.ids(r.Context(), o)
	if err != nil {
		s.fail(w, err)
		return
	}
	step := c.Status
	if step == "seen" {
		step = "new"
	}
	steps := slices.DeleteFunc(slices.Clone(allMoves), func(m move) bool { // the current one stays, marked
		return m.Status != step && !slices.Contains(movesFor(c), m)
	})
	v := pageView{Page: "card", Notice: s.notice(r), Card: c, Step: step, Steps: steps, Origin: o, Total: len(list)}
	if i := slices.Index(list, id); i >= 0 {
		v.Pos = i + 1
		if i > 0 {
			v.Prev = list[i-1]
		}
		if i+1 < len(list) {
			v.Next = list[i+1]
		}
	}
	s.render(w, http.StatusOK, "card", v)
}

func (s *server) image(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data, key, err := s.svc.Image(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if data == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-cache") // ask every time: after logout it must not open
	w.Header().Set("ETag", strconv.Quote(key))
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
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
	keep := url.Values{} // the list the card was opened from
	back := func(q url.Values) {
		for k, v := range keep {
			q[k] = v
		}
		http.Redirect(w, r, path+"?"+q.Encode(), http.StatusSeeOther)
	}
	if err := r.ParseForm(); err != nil {
		back(url.Values{"error": {"bad"}})
		return
	}
	if p := paths[r.PostFormValue("page")]; p != "" {
		path = p
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		back(url.Values{"error": {"bad"}})
		return
	}
	from, to, reason := r.PostFormValue("from"), r.PostFormValue("status"), r.PostFormValue("reason")
	next := path
	if r.PostFormValue("page") == "card" {
		path = fmt.Sprintf("/cards/%d", id)
		next = path
		if o := (origin{r.PostFormValue("list"), r.PostFormValue("q")}); paths[o.From] != "" {
			keep = o.values()
			// Going through new cards: an answer opens the next one.
			if o.From == "new" && (from == "new" || from == "seen") && to != "new" && to != "seen" {
				list, err := s.ids(r.Context(), o)
				if err != nil {
					s.fail(w, err)
					return
				}
				if i := slices.Index(list, id); i >= 0 && i+1 < len(list) {
					next = fmt.Sprintf("/cards/%d", list[i+1])
				} else if i >= 0 {
					next = "/"
				}
			}
		}
	}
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
		if path = next; path == "/" {
			keep = nil
		}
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

var (
	typeNames = map[string]string{"internship": "Стажування", "grant": "Грант", "event": "Подія", "job": "Робота",
		"practice": "Практика", "other": "Інше"}
	formatNames = map[string]string{"remote": "онлайн", "offline": "офлайн", "hybrid": "гібрид"}
	weekdays    = [...]string{"неділя", "понеділок", "вівторок", "середа", "четвер", "п’ятниця", "субота"}
	months      = [...]string{"січня", "лютого", "березня", "квітня", "травня", "червня", "липня", "серпня",
		"вересня", "жовтня", "листопада", "грудня"}
)

// date applies f to a YYYY-MM-DD date; anything else is shown as it is.
func date(d string, f func(time.Time) string) string {
	t, err := time.Parse(time.DateOnly, d)
	if err != nil {
		return d
	}
	return f(t)
}

func dayNumber(d string) string {
	return date(d, func(t time.Time) string { return strconv.Itoa(t.Day()) })
}
func monthName(d string) string {
	return date(d, func(t time.Time) string { return months[t.Month()-1] })
}
func weekday(d string) string {
	return date(d, func(t time.Time) string { return weekdays[t.Weekday()] })
}
func longDay(d string) string {
	return date(d, func(t time.Time) string {
		return fmt.Sprintf("%d %s %d, %s", t.Day(), months[t.Month()-1], t.Year(), weekdays[t.Weekday()])
	})
}

// due is the short deadline: how long is left when it is near, the date when it is far.
func due(c opps.Card) string {
	if n := c.DaysLeft; n != nil && isOpen(c.Status) {
		switch {
		case *n < 0:
			return "дедлайн минув"
		case *n == 0:
			return "сьогодні"
		case *n == 1:
			return "завтра"
		case *n <= 14:
			return "ще " + days(*n)
		}
	}
	return "до " + dayNumber(c.Deadline) + " " + monthName(c.Deadline)
}

// days: "2 дні", "5 днів", "21 день".
func days(n int) string {
	word := "днів"
	if n%100 < 11 || n%100 > 14 {
		switch n % 10 {
		case 1:
			word = "день"
		case 2, 3, 4:
			word = "дні"
		}
	}
	return fmt.Sprintf("%d %s", n, word)
}

// when: "12 грудня 2026, субота, 19:00–21:00".
func when(c opps.Card) string {
	d, t, _ := strings.Cut(c.EventStart, " ")
	out := longDay(d)
	if t != "" {
		out += ", " + t
		if c.EventEnd != "" {
			out += "–" + c.EventEnd
		}
	}
	return out
}

func urgent(n *int) bool { return n != nil && *n <= 3 }

// isOpen: the deadline still matters for this card (nothing is sent yet).
func isOpen(status string) bool {
	return !slices.Contains([]string{"applied", "accepted", "rejected"}, status)
}
