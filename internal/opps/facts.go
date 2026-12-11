package opps

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Facts are plain facts the LLM reads from a post. They are features for the ML
// model; whether the student wants the card is the model's decision, not the LLM's.
// Empty / 0 = the post does not say.
type Facts struct {
	Paid     string   `json:"paid,omitempty"`
	MinYear  int      `json:"min_year,omitempty"`
	Language string   `json:"language,omitempty"`
	Effort   string   `json:"effort,omitempty"`
	Tags     []string `json:"tags,omitempty"`
}

// Validate normalizes the facts and lists every problem.
func (f *Facts) Validate() []string {
	var p []string
	f.Paid, f.Language, f.Effort = strings.TrimSpace(f.Paid), strings.TrimSpace(f.Language), strings.TrimSpace(f.Effort)
	oneOf := func(field, v string, vals []string) {
		if v != "" && !slices.Contains(vals, v) {
			p = append(p, field+": one of "+strings.Join(vals, ", ")+", or empty when the post does not say")
		}
	}
	oneOf("paid", f.Paid, PaidValues)
	oneOf("language", f.Language, Languages)
	oneOf("effort", f.Effort, Efforts)
	if f.MinYear < 0 || f.MinYear > 6 {
		p = append(p, "min_year: lowest year of study allowed, 1-6, or 0 when any year can apply")
	}
	f.Tags = trimAll(f.Tags)
	if len(f.Tags) > 8 {
		p = append(p, "tags: at most 8")
	}
	for i, t := range f.Tags {
		f.Tags[i] = strings.ToLower(t)
		checkLen(&p, "each tag", t, 1, 30)
	}
	return p
}

// columns: paid, min_year, language, effort, tags (SQL NULL when not said).
func (f Facts) columns() []any {
	var tags, year any
	if len(f.Tags) > 0 {
		t, _ := json.Marshal(f.Tags)
		tags = string(t)
	}
	if f.MinYear > 0 {
		year = f.MinYear
	}
	return []any{null(f.Paid), year, null(f.Language), null(f.Effort), tags}
}

// FactsTask is a card created before facts existed, with its source text.
type FactsTask struct {
	OpportunityID int64  `json:"opportunity_id"`
	Title         string `json:"title"`
	Requirements  string `json:"requirements,omitempty"`
	Summary       string `json:"summary,omitempty"`
	Text          string `json:"source_text"`
	Truncated     bool   `json:"truncated,omitempty"`
}

type FactsTasks struct {
	Remaining int         `json:"remaining_total"`
	Cards     []FactsTask `json:"cards"`
}

// CardsWithoutFacts returns cards whose facts were never filled (newest first).
func (s *Service) CardsWithoutFacts(ctx context.Context, limit int) (FactsTasks, error) {
	var out FactsTasks
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunities WHERE facts_at IS NULL`).Scan(&out.Remaining); err != nil {
		return out, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT o.id, o.title, COALESCE(o.requirements, ''), COALESCE(o.summary, ''),
		COALESCE((SELECT group_concat(r.title || char(10) || r.body, char(10) || '---' || char(10))
		          FROM opportunity_sources s JOIN raw_items r ON r.id = s.raw_item_id WHERE s.opportunity_id = o.id), '')
		FROM opportunities o WHERE o.facts_at IS NULL ORDER BY o.id DESC LIMIT ?`, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	out.Cards = []FactsTask{}
	for rows.Next() {
		var t FactsTask
		if err := rows.Scan(&t.OpportunityID, &t.Title, &t.Requirements, &t.Summary, &t.Text); err != nil {
			return out, err
		}
		if r := []rune(t.Text); len(r) > maxText {
			t.Text, t.Truncated = string(r[:maxText]), true
		}
		out.Cards = append(out.Cards, t)
	}
	return out, rows.Err()
}

// SetFacts fills the facts of an existing card (all of them: empty = not said).
func (s *Service) SetFacts(ctx context.Context, id int64, f Facts) error {
	if p := f.Validate(); len(p) > 0 {
		return &ValidationError{p}
	}
	if err := s.exists(ctx, id); err != nil {
		return err
	}
	now := s.stamp()
	_, err := s.DB.ExecContext(ctx, `UPDATE opportunities SET paid = ?, min_year = ?, language = ?, effort = ?, tags = ?,
		facts_at = ?, updated_at = ? WHERE id = ?`, append(f.columns(), now, now, id)...) // updated_at: score.py re-scores it
	if err != nil {
		return fmt.Errorf("set facts: %w", err)
	}
	return nil
}
