// radar — KSE opportunity radar CLI.
//
//	radar collect notion   fetch the source, diff by content hash, store in SQLite
//	radar images [-days N] download pictures of older Slack posts (once; collect does it for new ones)
//	radar runs             show the last runs (health of sources)
//	radar items [-n 20]    show the newest raw items
//	radar mcp              MCP server (stdio) for the AI normalizer and digest
//	radar top [-n 10]      best open opportunity cards
//	radar stats [-days 30] metrics: source health, funnel, AI quality
//	radar tg sync          read replies in the Telegram bot once: statuses, feedback, /top, /stats, reminders
//	radar tg serve         the same, always on (long polling): answers in seconds
//	radar web              the board in a browser: cards by status, deadlines
//	radar web passwd       make the password hash for it
//
// Exit code 2 means "alert": a source returned 0 items or failed.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"
	"github.com/ganfay/opportunity-radar/internal/collector/gmail"
	"github.com/ganfay/opportunity-radar/internal/collector/notion"
	"github.com/ganfay/opportunity-radar/internal/collector/slack"
	"github.com/ganfay/opportunity-radar/internal/google"
	"github.com/ganfay/opportunity-radar/internal/secrets"
	"github.com/ganfay/opportunity-radar/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if err == errAlert {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

var errAlert = fmt.Errorf("source alert (see above)")

func defaultDBPath() string {
	if p := os.Getenv("RADAR_DB"); p != "" {
		return p
	}
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "opportunity-radar", "radar.db")
}

func usage() error {
	return fmt.Errorf("usage: radar [-db path] collect notion|slack|gmail|all | images [-days N] | google login | slack channels | secrets init|check | runs | items [-n N] | top [-n N] | stats [-days N] | tg sync|serve|preview|card ID|mlchart | digest send [-note-file F] | labels [backfill] | ml train|score|eval | web [-addr A] [-trust-proxy] | web passwd | mcp")
}

// newNotion: the public Notion site from RADAR_NOTION_SITE / RADAR_NOTION_PAGES.
func newNotion(logf func(string, ...any)) (collector.Collector, error) {
	site := strings.TrimSpace(os.Getenv("RADAR_NOTION_SITE"))
	if site == "" {
		return nil, fmt.Errorf("RADAR_NOTION_SITE is not set (see .env.example)")
	}
	if !notionSite.MatchString(site) {
		return nil, fmt.Errorf("RADAR_NOTION_SITE: must look like https://name.notion.site")
	}
	targets, err := notion.ParseTargets(os.Getenv("RADAR_NOTION_PAGES"))
	if err != nil {
		return nil, fmt.Errorf("RADAR_NOTION_PAGES: %w", err)
	}
	c := notion.New(site, targets)
	c.Log = logf
	return c, nil
}

var (
	slackWorkspace = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	notionSite     = regexp.MustCompile(`^https://[a-z0-9][a-z0-9-]{0,62}\.notion\.site/?$`)
)

// envList splits a comma-separated setting.
func envList(key string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// newGmail: the KSE inbox. Not logged in yet = (nil, nil), so "collect all" just skips it.
func newGmail(logf func(string, ...any)) (collector.Collector, error) {
	g, err := google.New(filepath.Dir(secrets.DefaultPath()))
	if err != nil {
		return nil, err
	}
	if !g.LoggedIn() {
		return nil, nil
	}
	return &gmail.Collector{G: g, Query: os.Getenv("RADAR_GMAIL_QUERY"), Log: logf}, nil
}

func newSlack(logf func(string, ...any)) (*slack.Collector, error) {
	sec, err := secrets.Load(secrets.DefaultPath())
	if err != nil {
		return nil, err
	}
	tok, err := sec.Get("SLACK_XOXC")
	if err != nil {
		return nil, err
	}
	cookie, err := sec.Get("SLACK_D_COOKIE")
	if err != nil {
		return nil, err
	}
	if err := checkSlackSecrets(tok.Value(), cookie.Value()); err != nil {
		return nil, err
	}
	workspace := strings.TrimSpace(os.Getenv("RADAR_SLACK_WORKSPACE"))
	channels := envList("RADAR_SLACK_CHANNELS")
	if workspace == "" || len(channels) == 0 {
		return nil, fmt.Errorf("RADAR_SLACK_WORKSPACE and RADAR_SLACK_CHANNELS must be set (see .env.example)")
	}
	if !slackWorkspace.MatchString(workspace) { // it becomes the host the token is sent to
		return nil, fmt.Errorf("RADAR_SLACK_WORKSPACE: only the subdomain, like \"myteam\" (a-z, 0-9, -)")
	}
	return &slack.Collector{
		Client:    slack.NewClient(workspace, tok, cookie),
		Workspace: workspace,
		Channels:  channels,
		Lookback:  14 * 24 * time.Hour,
		Now:       time.Now,
		Log:       logf,
	}, nil
}

// checkSlackSecrets catches copy-paste mistakes before Slack says "invalid_auth".
// Messages describe the problem, never the value.
func checkSlackSecrets(tok, cookie string) error {
	for name, v := range map[string]string{"SLACK_XOXC": tok, "SLACK_D_COOKIE": cookie} {
		if strings.ContainsRune(v, '…') {
			return fmt.Errorf("%s contains '…': the browser console shortened it; copy it with copy(...) instead", name)
		}
		for _, r := range v {
			if r > 127 || r <= ' ' {
				return fmt.Errorf("%s contains a non-ASCII or space character: copy it again", name)
			}
		}
	}
	if !strings.HasPrefix(tok, "xoxc-") || len(strings.Split(tok, "-")) != 5 {
		return fmt.Errorf("SLACK_XOXC must look like xoxc-<n>-<n>-<n>-<hex>")
	}
	if !strings.HasPrefix(cookie, "xoxd-") {
		return fmt.Errorf("SLACK_D_COOKIE must start with xoxd- (the cookie named exactly \"d\")")
	}
	return nil
}

func printSlackChannels(ctx context.Context, sc *slack.Collector) error {
	url, user, err := sc.Client.AuthTest(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("logged in to %s as %s\n", url, user)
	chs, err := sc.Client.Channels(ctx)
	if err != nil {
		return err
	}
	sort.Slice(chs, func(i, j int) bool { return chs[i].NumMembers > chs[j].NumMembers })
	watched := map[string]bool{}
	for _, c := range sc.Channels {
		watched[strings.TrimPrefix(c, "#")] = true
	}
	for _, c := range chs {
		mark := "  "
		if watched[c.Name] {
			mark = "★ "
		}
		member := ""
		if c.IsMember {
			member = " (member)"
		}
		fmt.Printf("%s#%-35s %5d people%s\n", mark, c.Name, c.NumMembers, member)
	}
	return nil
}

func secretsCmd(sub string) error {
	path := secrets.DefaultPath()
	switch sub {
	case "init":
		if err := secrets.Init(path); err != nil {
			return err
		}
		fmt.Printf("created %s (mode 600). Open it in an editor and fill the values.\n", path)
		return nil
	case "check":
		s, err := secrets.Load(path)
		if err != nil {
			return err
		}
		keys := s.Keys()
		names := make([]string, 0, len(keys))
		for k := range keys {
			names = append(names, k)
		}
		sort.Strings(names)
		fmt.Printf("%s: mode OK\n", path)
		for _, k := range names {
			state := "empty"
			if keys[k] {
				state = "set"
			}
			fmt.Printf("  %-16s %s\n", k, state) // never the value
		}
		return nil
	}
	return usage()
}

func run(args []string) error {
	// One private file (secrets.env, 0600) holds secrets and RADAR_* settings.
	if sec, err := secrets.Load(secrets.DefaultPath()); err == nil {
		sec.ExportSettings()
	}
	fs := flag.NewFlagSet("radar", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return usage()
	}
	if fs.Arg(0) == "web" && fs.Arg(1) == "passwd" { // needs no database
		return webPasswd()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	switch fs.Arg(0) {
	case "collect":
		var cs []collector.Collector
		var alerted bool
		switch fs.Arg(1) {
		case "notion":
			nc, err := newNotion(logf)
			if err != nil {
				return err
			}
			cs = append(cs, nc)
		case "slack":
			sc, err := newSlack(logf)
			if err != nil {
				return err
			}
			cs = append(cs, sc)
		case "gmail":
			gc, err := newGmail(logf)
			if err != nil {
				return err
			}
			if gc == nil {
				return fmt.Errorf("gmail: not logged in, run: radar google login")
			}
			cs = append(cs, gc)
		case "all":
			if nc, err := newNotion(logf); err != nil {
				fmt.Fprintln(os.Stderr, "ALERT: notion not configured:", err)
				alerted = true
			} else {
				cs = append(cs, nc)
			}
			if gc, err := newGmail(logf); err != nil {
				fmt.Fprintln(os.Stderr, "ALERT: gmail:", err)
				alerted = true
			} else if gc != nil {
				cs = append(cs, gc)
			}
			if sc, err := newSlack(logf); err != nil {
				fmt.Fprintln(os.Stderr, "ALERT: slack not configured:", err)
				alerted = true
			} else {
				cs = append(cs, sc)
			}
		default:
			return usage()
		}
		// Run every source even if one fails: a dead Slack session must not hide Notion news.
		for _, c := range cs {
			if err := collect(ctx, st, c); err == errAlert {
				alerted = true
			} else if err != nil {
				return err
			}
		}
		if alerted {
			return errAlert
		}
		return nil
	case "images": // radar images [-days N]: pictures for posts collected before pictures were stored
		return imagesCmd(ctx, st, fs.Args()[1:], logf)
	case "google": // radar google login: connect the KSE account (read-only mail + calendar)
		if fs.Arg(1) != "login" {
			return usage()
		}
		g, err := google.New(filepath.Dir(secrets.DefaultPath()))
		if err != nil {
			return err
		}
		email, err := g.Login(ctx)
		if err != nil {
			return err
		}
		fmt.Println("google: connected", email)
		return nil
	case "slack":
		if fs.Arg(1) != "channels" {
			return usage()
		}
		sc, err := newSlack(logf)
		if err != nil {
			return err
		}
		return printSlackChannels(ctx, sc)
	case "secrets":
		return secretsCmd(fs.Arg(1))
	case "runs":
		return printRuns(ctx, st)
	case "mcp":
		return mcpCmd(ctx, st)
	case "web": // radar web: the board in a browser
		return webCmd(ctx, st, fs.Args()[1:])
	case "ml": // radar ml train|score|eval: the Python model in ml/
		return mlCmd(ctx, st.Path(), fs.Arg(1))
	case "labels": // radar labels [backfill]: ML training labels
		return labelsCmd(ctx, st, fs.Arg(1))
	case "tg":
		if fs.Arg(1) == "serve" {
			return tgServe(ctx, st)
		}
		if fs.Arg(1) == "card" { // radar tg card ID: send one card with its buttons
			id, err := strconv.ParseInt(fs.Arg(2), 10, 64)
			if err != nil {
				return usage()
			}
			return tgCard(ctx, st, id)
		}
		if fs.Arg(1) == "mlchart" { // radar tg mlchart: send the weekly model chart now
			b, err := newBot(st)
			if err != nil {
				return err
			}
			b.sendMLChart(ctx, st)
			return nil
		}
		if fs.Arg(1) == "preview" { // test of variant A: radar tg preview ["AI note"]
			return tgPreview(ctx, st, strings.Join(fs.Args()[2:], " "))
		}
		if fs.Arg(1) != "sync" {
			return usage()
		}
		return tgSync(ctx, st)
	case "digest": // radar digest send [--note-file F]: code builds and sends the digest
		sub := flag.NewFlagSet("digest", flag.ContinueOnError)
		noteFile := sub.String("note-file", "", "AI note (HTML) to send before the digest; missing file = no note")
		if fs.Arg(1) == "show" { // radar digest show: print what would be sent now (sends nothing)
			return digestShow(ctx, st, sub.Parse(fs.Args()[2:]) == nil && fs.Arg(2) == "evening")
		}
		if fs.Arg(1) != "send" {
			return usage()
		}
		if err := sub.Parse(fs.Args()[2:]); err != nil {
			return err
		}
		note := ""
		if *noteFile != "" {
			if data, err := os.ReadFile(*noteFile); err == nil {
				note = string(data)
			}
		}
		return digestSend(ctx, st, note, *noteFile)
	case "top":
		sub := flag.NewFlagSet("top", flag.ContinueOnError)
		n := sub.Int("n", 10, "how many")
		if err := sub.Parse(fs.Args()[1:]); err != nil {
			return err
		}
		return printTop(ctx, st, *n)
	case "stats":
		sub := flag.NewFlagSet("stats", flag.ContinueOnError)
		days := sub.Int("days", 30, "period")
		if err := sub.Parse(fs.Args()[1:]); err != nil {
			return err
		}
		return printStats(ctx, st, *days)
	case "items":
		sub := flag.NewFlagSet("items", flag.ContinueOnError)
		n := sub.Int("n", 20, "how many")
		if err := sub.Parse(fs.Args()[1:]); err != nil {
			return err
		}
		return printItems(ctx, st, *n)
	}
	return usage()
}

func collect(ctx context.Context, st *store.Store, c collector.Collector) error {
	started := time.Now()
	prior, err := st.Prior(ctx, c.Name())
	if err != nil {
		return err
	}
	res, runErr := c.Collect(ctx, prior)

	var alerts []string
	if runErr != nil {
		alerts = append(alerts, fmt.Sprintf("%s failed: %v", c.Name(), runErr))
	}
	for target, n := range res.Counts {
		if n == 0 {
			alerts = append(alerts, fmt.Sprintf("%s: %q returned 0 items", c.Name(), target))
		}
	}
	alerts = append(alerts, res.Warnings...)
	if runErr == nil && len(res.Items) == 0 {
		alerts = append(alerts, fmt.Sprintf("%s returned 0 items in total", c.Name()))
	}

	stats, err := st.SaveRun(ctx, c.Name(), started, res, alerts, runErr)
	if err != nil {
		return fmt.Errorf("save run: %w", err)
	}
	saveImages(ctx, st, c, res.Items, time.Minute)
	fmt.Printf("%s run #%d in %s: seen %d, new %d, changed %d, gone %d\n",
		c.Name(), stats.RunID, time.Since(started).Round(time.Second), stats.Seen, stats.New, stats.Changed, stats.Gone)
	for _, a := range alerts {
		fmt.Fprintln(os.Stderr, "ALERT:", a)
	}
	if len(alerts) > 0 {
		return errAlert
	}
	return nil
}

func printRuns(ctx context.Context, st *store.Store) error {
	rows, err := st.DB().QueryContext(ctx, `SELECT id, source, started_at, items_seen, items_new, items_changed, items_gone, ok, COALESCE(error,''), alerts
		FROM runs ORDER BY id DESC LIMIT 10`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, seen, nw, ch, gone, ok int
		var src, started, errText, alerts string
		if err := rows.Scan(&id, &src, &started, &seen, &nw, &ch, &gone, &ok, &errText, &alerts); err != nil {
			return err
		}
		status := "OK"
		if ok == 0 {
			status = "ALERT " + alerts + " " + errText
		}
		fmt.Printf("#%d %-7s %s seen=%d new=%d changed=%d gone=%d %s\n", id, src, started, seen, nw, ch, gone, status)
	}
	return rows.Err()
}

func printItems(ctx context.Context, st *store.Store, n int) error {
	rows, err := st.DB().QueryContext(ctx, `SELECT source, kind, parent, title, COALESCE(json_extract(meta, '$.Deadline'), ''), length(body), last_changed_at
		FROM raw_items WHERE gone_at IS NULL ORDER BY last_changed_at DESC, id DESC LIMIT ?`, n)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var src, kind, parent, title, deadline, changed string
		var bodyLen int
		if err := rows.Scan(&src, &kind, &parent, &title, &deadline, &bodyLen, &changed); err != nil {
			return err
		}
		if deadline != "" {
			deadline = " ⏰" + deadline
		}
		fmt.Printf("[%s/%s] %s — %s%s (%d chars)\n", src, kind, parent, title, deadline, bodyLen)
	}
	return rows.Err()
}
