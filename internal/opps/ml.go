package opps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"sort"
)

// The model lives in ml/ (Python): it writes ml_scores (P per card) and ml_runs
// (threshold + metrics). Once a run exists, the digest is chosen by the model:
// fresh cards with P >= threshold are shown, the rest are hidden, and a few hidden
// ones still go out as 🎲 so we learn what the model misses.

// ExploreShare of the hidden fresh cards go out as 🎲 (at least 1 when any is hidden).
const (
	ExploreShare = 0.3
	ExploreMax   = 2
	DigestMaxNew = 8 // more than this waits for the next digest (still fresh)
)

type MLRun struct {
	Version   string          `json:"model_version"`
	Labels    int             `json:"n_labels"`
	Threshold float64         `json:"threshold"`
	Metrics   json.RawMessage `json:"metrics"`
	At        string          `json:"created_at"`
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func mlActive(ctx context.Context, db queryer) bool {
	var n int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ml_runs`).Scan(&n)
	return n > 0
}

// MLRuns returns training runs, newest first (nil = no model yet).
func (s *Service) MLRuns(ctx context.Context, limit int) ([]MLRun, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT model_version, n_labels, COALESCE(threshold, 0), metrics, created_at
		FROM ml_runs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MLRun
	for rows.Next() {
		var r MLRun
		var m string
		if err := rows.Scan(&r.Version, &r.Labels, &r.Threshold, &m, &r.At); err != nil {
			return nil, err
		}
		r.Metrics = json.RawMessage(m)
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestMLRun: the model in use, or nil.
func (s *Service) LatestMLRun(ctx context.Context) (*MLRun, error) {
	rs, err := s.MLRuns(ctx, 1)
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return &rs[0], nil
}

// ModelPick is the model's choice among fresh cards.
type ModelPick struct {
	Show    []Card // P >= threshold (or not scored yet and fit >= MinCardFit), best first, max DigestMaxNew
	Explore []Card // 🎲: random hidden ones
	Hidden  int    // hidden and not explored
	Waiting int    // above the threshold but over DigestMaxNew: next digest
}

// PickFresh splits fresh cards (never shown, untouched, deadline not passed) by the model.
func (s *Service) PickFresh(ctx context.Context, threshold float64, rnd *rand.Rand) (ModelPick, error) {
	var mp ModelPick
	cs, err := s.cards(ctx, `WHERE COALESCE(st.status, 'new') = 'new'
		AND NOT EXISTS (SELECT 1 FROM digest_shown d WHERE d.opportunity_id = o.id)
		AND NOT EXISTS (SELECT 1 FROM labels l WHERE l.opportunity_id = o.id) -- already answered in /label
		AND (o.deadline IS NULL OR o.deadline >= ?)`, s.today())
	if err != nil {
		return mp, err
	}
	score := func(c Card) float64 {
		if c.P >= 0 {
			return c.P
		}
		return float64(c.FitScore) / 100 // not scored yet: Gemini's fit
	}
	var show, hidden []Card
	for _, c := range cs {
		if (c.P >= 0 && c.P >= threshold) || (c.P < 0 && c.FitScore >= MinCardFit) {
			show = append(show, c)
		} else {
			hidden = append(hidden, c)
		}
	}
	sort.SliceStable(show, func(i, j int) bool { return score(show[i]) > score(show[j]) })
	if len(show) > DigestMaxNew {
		mp.Waiting = len(show) - DigestMaxNew
		show = show[:DigestMaxNew]
	}
	mp.Show = show
	if len(hidden) > 0 {
		k := min(max(int(float64(len(hidden))*ExploreShare), 1), ExploreMax)
		if rnd == nil {
			rnd = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
		}
		rnd.Shuffle(len(hidden), func(i, j int) { hidden[i], hidden[j] = hidden[j], hidden[i] })
		mp.Explore = hidden[:k]
		mp.Hidden = len(hidden) - k
	}
	return mp, nil
}

// HiddenForReview: up to n fresh cards from the last `days` days that the model
// hides (P < threshold), never labeled, highest P first (the closest calls). For the
// weekly "сховані — точно?" section; exclude = cards already in this digest.
func (s *Service) HiddenForReview(ctx context.Context, threshold float64, days, n int, exclude []int64) ([]Card, error) {
	since := s.now().AddDate(0, 0, -days).UTC().Format("2006-01-02T15:04:05Z")
	cs, err := s.cards(ctx, `WHERE COALESCE(st.status, 'new') = 'new'
		AND NOT EXISTS (SELECT 1 FROM digest_shown d WHERE d.opportunity_id = o.id)
		AND NOT EXISTS (SELECT 1 FROM labels l WHERE l.opportunity_id = o.id)
		AND (o.deadline IS NULL OR o.deadline >= ?) AND o.created_at >= ?
		AND ms.p IS NOT NULL AND ms.p < ?
		ORDER BY ms.p DESC`, s.today(), since, threshold)
	if err != nil {
		return nil, err
	}
	skip := map[int64]bool{}
	for _, id := range exclude {
		skip[id] = true
	}
	var out []Card
	for _, c := range cs {
		if !skip[c.ID] && len(out) < n {
			out = append(out, c)
		}
	}
	return out, nil
}

// MLNotReady is returned by code paths that need a model.
var MLNotReady = errors.New("модель ще не навчена: radar ml train")
