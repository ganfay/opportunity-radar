// Package store keeps radar state in a local SQLite file.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"

	_ "modernc.org/sqlite" // pure Go driver, no cgo
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type Store struct {
	db   *sql.DB
	path string
}

// Open creates the DB file (dir 0700) and applies pending migrations.
func Open(path string) (*Store, error) {
	if strings.ContainsAny(path, "?#") { // would be read as DSN parameters
		return nil, fmt.Errorf("db path %q: must not contain ? or #", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// immediate: a transaction takes the write lock at BEGIN, where busy_timeout works. The default
	// (deferred) fails at once with SQLITE_BUSY when another process wrote after its first read.
	dsn := "file:" + path + "?_txlock=immediate&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one writer; keeps things simple and safe
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) DB() *sql.DB  { return s.db }

// Path is the DB file (ml/ scripts get it as RADAR_DB).
func (s *Store) Path() string { return s.path }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return err
	}
	names, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		applied := func(q interface{ QueryRow(string, ...any) *sql.Row }) (bool, error) {
			var n int
			err := q.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name = ?`, name).Scan(&n)
			return n > 0, err
		}
		if ok, err := applied(s.db); err != nil {
			return err
		} else if ok {
			continue
		}
		src, err := migrationsFS.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		// Again, now with the write lock: another process may have just done it.
		if ok, err := applied(tx); err != nil || ok {
			tx.Rollback()
			if err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(string(src)); err != nil {
			tx.Rollback()
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`, name, now()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

type prior map[string][2]string

func (p prior) Lookup(id string) (string, string, bool) {
	v, ok := p[id]
	return v[0], v[1], ok
}

// Prior loads version+body of every known item of a source.
func (s *Store) Prior(ctx context.Context, source string) (collector.Prior, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT external_id, source_version, body FROM raw_items WHERE source = ?`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	p := prior{}
	for rows.Next() {
		var id, ver, body string
		if err := rows.Scan(&id, &ver, &body); err != nil {
			return nil, err
		}
		p[id] = [2]string{ver, body}
	}
	return p, rows.Err()
}

// RunStats is what one run changed.
type RunStats struct {
	RunID                    int64
	Seen, New, Changed, Gone int
	Alerts                   []string
}

// SaveRun writes the items and the run record in one transaction.
// Items missing from a healthy snapshot run are marked gone; an unhealthy run
// (error or alerts) never marks anything gone, so a broken source can't wipe the list.
func (s *Store) SaveRun(ctx context.Context, source string, started time.Time, res collector.Result, alerts []string, runErr error) (RunStats, error) {
	st := RunStats{Alerts: alerts}
	ts := now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer tx.Rollback()

	seen := make(map[string]bool, len(res.Items))
	for _, it := range res.Items {
		if seen[it.ExternalID] {
			continue // the same row can appear twice (several views); first one wins
		}
		seen[it.ExternalID] = true
		st.Seen++
		meta, err := json.Marshal(it.Meta)
		if err != nil {
			return st, fmt.Errorf("meta of %s: %w", it.ExternalID, err)
		}
		hash := it.Hash()
		var oldHash string
		err = tx.QueryRowContext(ctx, `SELECT content_hash FROM raw_items WHERE source = ? AND external_id = ?`, source, it.ExternalID).Scan(&oldHash)
		switch {
		case err == sql.ErrNoRows:
			st.New++
			_, err = tx.ExecContext(ctx, `INSERT INTO raw_items
				(source, external_id, kind, parent, url, title, body, meta, source_version, content_hash,
				 first_seen_at, last_seen_at, last_changed_at)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				source, it.ExternalID, it.Kind, it.Parent, it.URL, it.Title, it.Body, string(meta), it.Version, hash, ts, ts, ts)
		case err != nil:
			return st, err
		case oldHash != hash:
			st.Changed++
			_, err = tx.ExecContext(ctx, `UPDATE raw_items SET kind=?, parent=?, url=?, title=?, body=?, meta=?,
				source_version=?, content_hash=?, last_seen_at=?, last_changed_at=?, gone_at=NULL
				WHERE source=? AND external_id=?`,
				it.Kind, it.Parent, it.URL, it.Title, it.Body, string(meta), it.Version, hash, ts, ts, source, it.ExternalID)
		default:
			_, err = tx.ExecContext(ctx, `UPDATE raw_items SET source_version=?, last_seen_at=?, gone_at=NULL
				WHERE source=? AND external_id=?`, it.Version, ts, source, it.ExternalID)
		}
		if err != nil {
			return st, err
		}
	}

	healthy := runErr == nil && len(alerts) == 0
	if healthy && res.Snapshot {
		r, err := tx.ExecContext(ctx, `UPDATE raw_items SET gone_at=? WHERE source=? AND gone_at IS NULL AND last_seen_at < ?`, ts, source, ts)
		if err != nil {
			return st, err
		}
		n, _ := r.RowsAffected()
		st.Gone = int(n)
	}

	alertsJSON, _ := json.Marshal(append([]string{}, alerts...))
	var errText any
	if runErr != nil {
		errText = runErr.Error()
	}
	r, err := tx.ExecContext(ctx, `INSERT INTO runs
		(source, started_at, finished_at, items_seen, items_new, items_changed, items_gone, ok, error, alerts)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		source, started.UTC().Format(time.RFC3339), ts, st.Seen, st.New, st.Changed, st.Gone, boolInt(healthy), errText, string(alertsJSON))
	if err != nil {
		return st, err
	}
	st.RunID, _ = r.LastInsertId()
	return st, tx.Commit()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// GetKV returns a stored value ("" if missing).
func (s *Store) GetKV(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

func (s *Store) SetKV(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
