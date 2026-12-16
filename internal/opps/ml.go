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
// (threshold, metrics, mode). train.py measures the model on held-out cards (nested cross-validation) and
// sets mode "model" only if it beats the plain rule "hide fit < MinCardFit": then
// fresh cards with P >= threshold are shown. In mode "rule" the rule hides and the
// model only orders. Either way a few hidden cards go out as 🎲, so we learn what
// the filter misses.

const (
	// ExploreMax hidden fresh cards go out as 🎲 in a morning digest. One is enough: of 32
	// labeled cards under the fit floor the student wanted none (16.12.2026), so this
	// only guards against the filter going wrong later.
	ExploreMax   = 1
	DigestMaxNew = 8 // more than this waits for the next digest (still fresh)
	StrongFit    = 50
)

// Strong cards open the digest; the other cards the filter keeps are folded under
// them ("може бути"), so nothing is lost but they do not shout. A plain rule, because on
// 103 labeled cards no model beat it: strong = 24 wanted of 31, folded = 8 of 40.
func (c Card) Strong() bool {
	return c.FitScore >= StrongFit || c.Type == "grant" || c.Type == "internship" || c.Type == "practice"
}

type MLRun struct {
	Version   string          `json:"model_version"`
	Labels    int             `json:"n_labels"`
	Threshold float64         `json:"threshold"`
	Metrics   json.RawMessage `json:"metrics"`
	At        string          `json:"created_at"`
}

// UsesModel: the held-out check showed the model beats the rule. Old runs
// (before that check existed) do not say so, and fall back to the rule.
func (r *MLRun) UsesModel() bool {
	var m struct {
		Mode string `json:"mode"`
	}
	_ = json.Unmarshal(r.Metrics, &m)
	return m.Mode == "model"
}

// Policy decides what the digest hides.
type Policy struct {
	UseModel  bool
	Threshold float64
}

// PolicyOf: the policy of a run; nil = no model, the rule alone.
func PolicyOf(r *MLRun) Policy {
	if r == nil {
		return Policy{}
	}
	return Policy{UseModel: r.UsesModel(), Threshold: r.Threshold}
}

// Hides: below the model threshold (mode "model", scored card), else below the fit floor.
func (p Policy) Hides(c Card) bool {
	if p.UseModel && c.P >= 0 {
		return c.P < p.Threshold
	}
	return c.FitScore < MinCardFit
}

// rank: strong cards first, then scored cards by P, unscored ones (score.py failed) after them by fit:
// the two scales are not comparable.
func rank(cs []Card) {
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.Strong() != b.Strong() {
			return a.Strong()
		}
		if (a.P >= 0) != (b.P >= 0) {
			return a.P >= 0
		}
		if a.P >= 0 {
			return a.P > b.P
		}
		return a.FitScore > b.FitScore
	})
}

// freshWhere: new, never shown, deadline not passed, not answered in /label or 🎲.
// A status label (e.g. "#id пізніше", which brings a card back) does not count.
const freshWhere = `WHERE COALESCE(st.status, 'new') = 'new'
		AND NOT EXISTS (SELECT 1 FROM digest_shown d WHERE d.opportunity_id = o.id)
		AND NOT EXISTS (SELECT 1 FROM labels l WHERE l.opportunity_id = o.id AND l.origin <> 'status'
			AND l.id = (SELECT MAX(x.id) FROM labels x WHERE x.opportunity_id = o.id))
		AND (o.deadline IS NULL OR o.deadline >= ?)`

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

// ModelPick is the filter's choice among fresh cards.
type ModelPick struct {
	Show    []Card // not hidden by the policy, strong first, max DigestMaxNew
	Explore []Card // 🎲: random hidden ones
	Hidden  int    // hidden and not explored
	Waiting int    // shown but over DigestMaxNew: next digest
}

// PickFresh splits fresh cards by the policy.
func (s *Service) PickFresh(ctx context.Context, pol Policy, rnd *rand.Rand) (ModelPick, error) {
	var mp ModelPick
	cs, err := s.cards(ctx, freshWhere, s.today())
	if err != nil {
		return mp, err
	}
	var show, hidden []Card
	for _, c := range cs {
		if pol.Hides(c) {
			hidden = append(hidden, c)
		} else {
			show = append(show, c)
		}
	}
	rank(show)
	if len(show) > DigestMaxNew {
		mp.Waiting = len(show) - DigestMaxNew
		show = show[:DigestMaxNew]
	}
	mp.Show = show
	if len(hidden) > 0 {
		k := min(len(hidden), ExploreMax)
		if rnd == nil {
			rnd = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
		}
		rnd.Shuffle(len(hidden), func(i, j int) { hidden[i], hidden[j] = hidden[j], hidden[i] })
		mp.Explore = hidden[:k]
		mp.Hidden = len(hidden) - k
	}
	return mp, nil
}

// HiddenForReview: up to n fresh cards from the last `days` days that the policy
// hides, highest P first (the closest calls). For the weekly "сховані — точно?"
// section; exclude = cards already in this digest.
func (s *Service) HiddenForReview(ctx context.Context, pol Policy, days, n int, exclude []int64) ([]Card, error) {
	since := s.now().AddDate(0, 0, -days).UTC().Format("2006-01-02T15:04:05Z")
	cs, err := s.cards(ctx, freshWhere+` AND o.created_at >= ?`, s.today(), since)
	if err != nil {
		return nil, err
	}
	skip := map[int64]bool{}
	for _, id := range exclude {
		skip[id] = true
	}
	var out []Card
	for _, c := range cs {
		if !skip[c.ID] && pol.Hides(c) {
			out = append(out, c)
		}
	}
	rank(out)
	if len(out) > n {
		out = out[:n]
	}
	return out, nil
}

// MLNotReady is returned by code paths that need a model.
var MLNotReady = errors.New("модель ще не навчена: radar ml train")
