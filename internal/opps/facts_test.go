package opps

import (
	"strings"
	"testing"
)

func TestFactsValidatedAndStored(t *testing.T) {
	svc, items := setup(t)
	bad := SaveInput{Sources: ref(items["Go intern"]), Title: "Go стажування", Type: "internship", FitScore: score(50),
		FitReasons: []string{"Go"}, Facts: Facts{Paid: "maybe", Language: "de", Effort: "sometimes", MinYear: 9,
			Tags: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}}}
	got := problems(t, func() error { _, err := svc.Save(ctx, bad); return err }())
	for _, want := range []string{"paid", "language", "effort", "min_year", "tags"} {
		if !strings.Contains(got, want) {
			t.Errorf("no problem about %s in %q", want, got)
		}
	}
	r, err := svc.Save(ctx, SaveInput{Sources: ref(items["Go intern"]), Title: "Go стажування", Type: "internship",
		FitScore: score(50), FitReasons: []string{"Go"}, Facts: Facts{Paid: "yes", MinYear: 2, Language: "en",
			Effort: "part_time", Tags: []string{" Go ", "AI"}}})
	if err != nil {
		t.Fatal(err)
	}
	var paid, lang, effort, tags string
	var year int
	if err := svc.DB.QueryRowContext(ctx, `SELECT paid, min_year, language, effort, tags FROM opportunities WHERE id = ?`,
		r.OpportunityID).Scan(&paid, &year, &lang, &effort, &tags); err != nil {
		t.Fatal(err)
	}
	if paid != "yes" || year != 2 || lang != "en" || effort != "part_time" || tags != `["go","ai"]` {
		t.Fatalf("stored: %s %d %s %s %s", paid, year, lang, effort, tags)
	}
}
