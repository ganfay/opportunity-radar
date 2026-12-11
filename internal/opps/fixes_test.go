package opps

import (
	"testing"
	"time"
)

func TestSlotAcrossDST(t *testing.T) {
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Skip("no tzdata")
	}
	old := time.Local
	time.Local = kyiv
	t.Cleanup(func() { time.Local = old })
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 10, 25, 7, 30, 0, 0, kyiv), "2026-10-24/evening"}, // autumn change day, before 08:00
		{time.Date(2026, 10, 25, 9, 0, 0, 0, kyiv), "2026-10-25/morning"},
		{time.Date(2026, 3, 29, 8, 30, 0, 0, kyiv), "2026-03-29/morning"}, // spring change day
		{time.Date(2026, 3, 29, 2, 0, 0, 0, kyiv), "2026-03-28/evening"},
		{time.Date(2026, 3, 29, 19, 0, 0, 0, kyiv), "2026-03-29/evening"},
	} {
		at := c.at
		svc := &Service{Now: func() time.Time { return at }}
		if got, _ := svc.slot(); got != c.want {
			t.Errorf("%s: slot %s, want %s", at, got, c.want)
		}
	}
}

func TestSkipAfterInterestKeepsPositiveLabel(t *testing.T) {
	svc, items := setup(t)
	r, err := svc.Save(ctx, SaveInput{Sources: ref(items["Hackathon"]), Title: "Хакатон", Type: "event",
		FitScore: score(70), FitReasons: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetStatus(ctx, r.OpportunityID, "interested", ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetStatus(ctx, r.OpportunityID, "skipped", "почитав деталі, нецікаво"); err != nil {
		t.Fatal(err)
	}
	var l int
	if err := svc.DB.QueryRowContext(ctx, `SELECT label FROM labels WHERE opportunity_id = ? ORDER BY id DESC LIMIT 1`,
		r.OpportunityID).Scan(&l); err != nil || l != 1 {
		t.Fatalf("label %d %v: he did want to see it", l, err)
	}
}
