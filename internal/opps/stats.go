package opps

import (
	"context"
	"time"
)

// Stats answers three questions for a period:
//  1. Is the radar alive? (sources)
//  2. Does it bring things I act on? (funnel; North Star = applications)
//  3. Is the AI doing a good job? (normalizer errors, feedback, backlog)
type Stats struct {
	Days  int    `json:"days"`
	Since string `json:"since"`

	Sources []SourceStats `json:"sources"`

	// Funnel: each stage counts cards that reached it inside the period.
	RawNew       int `json:"raw_items_new"`
	SkippedByAI  int `json:"raw_items_skipped"`
	Cards        int `json:"cards_created"`
	Shown        int `json:"cards_shown_in_digest"`
	Interested   int `json:"interested"`
	Applying     int `json:"applying"`
	Applied      int `json:"applied"`
	Accepted     int `json:"accepted"`
	Rejected     int `json:"rejected"`
	SkippedByYou int `json:"skipped_by_you"`

	// North Star: applications this calendar month.
	AppliedThisMonth int `json:"applied_this_month"`

	Backlog        int            `json:"normalizer_backlog"`
	ToolCalls      int            `json:"tool_calls"`
	ToolErrors     int            `json:"tool_errors"`
	SaveErrors     int            `json:"save_opportunity_errors"`
	Feedback       map[string]int `json:"feedback"`
	MissedReported int            `json:"missed_reported"`
}

type SourceStats struct {
	Source   string `json:"source"`
	Runs     int    `json:"runs"`
	OKRuns   int    `json:"ok_runs"`
	ItemsNew int    `json:"items_new"`
	LastRun  string `json:"last_run"`
	LastOK   string `json:"last_ok,omitempty"`
}

func (s *Service) Stats(ctx context.Context, days int) (Stats, error) {
	if days <= 0 || days > 365 {
		days = 30
	}
	now := s.now().UTC()
	since := now.AddDate(0, 0, -days).Format(time.RFC3339)
	st := Stats{Days: days, Since: since, Feedback: map[string]int{}}

	rows, err := s.DB.QueryContext(ctx, `SELECT source, COUNT(*), SUM(ok), SUM(items_new), MAX(started_at),
		COALESCE(MAX(CASE WHEN ok = 1 THEN started_at END), '')
		FROM runs WHERE started_at >= ? GROUP BY source ORDER BY source`, since)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var x SourceStats
		if err := rows.Scan(&x.Source, &x.Runs, &x.OKRuns, &x.ItemsNew, &x.LastRun, &x.LastOK); err != nil {
			rows.Close()
			return st, err
		}
		st.Sources = append(st.Sources, x)
	}
	rows.Close()

	month := s.now().Format("2006-01") + "-01"
	monthStart, _ := time.ParseInLocation(dateLayout, month, s.now().Location())
	counts := []countQ{
		{&st.RawNew, `SELECT COUNT(*) FROM raw_items WHERE first_seen_at >= ?`, []any{since}},
		{&st.SkippedByAI, `SELECT COUNT(*) FROM raw_items WHERE normalize_note IS NOT NULL AND normalize_note NOT LIKE 'auto:%' AND last_changed_at >= ?`, []any{since}},
		{&st.Cards, `SELECT COUNT(*) FROM opportunities WHERE created_at >= ?`, []any{since}},
		{&st.Shown, `SELECT COUNT(DISTINCT opportunity_id) FROM digest_shown WHERE shown_on >= ?`, []any{since[:10]}},
		{&st.AppliedThisMonth, `SELECT COUNT(DISTINCT opportunity_id) FROM status_events e WHERE status = 'applied' AND created_at >= ?
			AND NOT EXISTS (SELECT 1 FROM status_events u WHERE u.opportunity_id = e.opportunity_id AND u.id > e.id
				AND u.status IN ('new', 'seen', 'interested', 'applying'))`, // taken back: a wrong tap is not an application
			[]any{monthStart.UTC().Format(time.RFC3339)}},
		{&st.Backlog, `SELECT COUNT(*) FROM raw_items WHERE ` + pendingWhere, nil},
		{&st.ToolCalls, `SELECT COUNT(*) FROM tool_calls WHERE at >= ?`, []any{since}},
		{&st.ToolErrors, `SELECT COUNT(*) FROM tool_calls WHERE ok = 0 AND at >= ?`, []any{since}},
		{&st.SaveErrors, `SELECT COUNT(*) FROM tool_calls WHERE ok = 0 AND tool = 'save_opportunity' AND at >= ?`, []any{since}},
		{&st.MissedReported, `SELECT COUNT(*) FROM feedback WHERE kind = 'missed' AND created_at >= ?`, []any{since}},
	}
	for status, dst := range map[string]*int{"interested": &st.Interested, "applying": &st.Applying, "applied": &st.Applied,
		"accepted": &st.Accepted, "rejected": &st.Rejected} {
		counts = append(counts, struct {
			dst  *int
			q    string
			args []any
		}{dst, `SELECT COUNT(DISTINCT opportunity_id) FROM status_events WHERE status = ? AND created_at >= ?`, []any{status, since}})
	}
	counts = append(counts, countQ{&st.SkippedByYou, `SELECT COUNT(DISTINCT opportunity_id) FROM status_events
		WHERE status = 'skipped' AND reason NOT LIKE 'source:%' AND created_at >= ?`, []any{since}})
	for _, c := range counts {
		if err := s.DB.QueryRowContext(ctx, c.q, c.args...).Scan(c.dst); err != nil {
			return st, err
		}
	}

	rows, err = s.DB.QueryContext(ctx, `SELECT kind, COUNT(*) FROM feedback WHERE created_at >= ? GROUP BY kind`, since)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return st, err
		}
		st.Feedback[k] = n
	}
	return st, rows.Err()
}

type countQ struct {
	dst  *int
	q    string
	args []any
}

// LogToolCall stores one MCP call for the metrics.
func (s *Service) LogToolCall(ctx context.Context, tool string, ok bool, d time.Duration, errText string) {
	if r := []rune(errText); len(r) > 500 {
		errText = string(r[:500])
	}
	_, _ = s.DB.ExecContext(ctx, `INSERT INTO tool_calls (tool, ok, ms, error, at) VALUES (?, ?, ?, ?, ?)`,
		tool, ok, d.Milliseconds(), null(errText), s.stamp())
}
