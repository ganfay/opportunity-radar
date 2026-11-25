// radar — KSE opportunity radar CLI.
//
//	radar collect notion   fetch the source, diff by content hash, store in SQLite
//	radar runs             show the last runs (health of sources)
//	radar items [-n 20]    show the newest raw items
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
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"
	"github.com/ganfay/opportunity-radar/internal/collector/notion"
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
	return fmt.Errorf("usage: radar [-db path] collect notion | runs | items [-n N]")
}

func run(args []string) error {
	fs := flag.NewFlagSet("radar", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	switch fs.Arg(0) {
	case "collect":
		if fs.Arg(1) != "notion" {
			return usage()
		}
		c := notion.New()
		c.Log = func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
		return collect(ctx, st, c)
	case "runs":
		return printRuns(ctx, st)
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
	if runErr == nil && len(res.Items) == 0 {
		alerts = append(alerts, fmt.Sprintf("%s returned 0 items in total", c.Name()))
	}

	stats, err := st.SaveRun(ctx, c.Name(), started, res, alerts, runErr)
	if err != nil {
		return fmt.Errorf("save run: %w", err)
	}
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
