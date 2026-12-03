package opps

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"
	"github.com/ganfay/opportunity-radar/internal/store"
)

var ctx = context.Background()

func setup(t *testing.T) (*Service, map[string]PendingItem) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	res := collector.Result{Items: []collector.Item{
		{ExternalID: "row:closed", Kind: "notion_row", Title: "Old job", Meta: map[string]any{"Status": "Closed"}},
		{ExternalID: "row:expired", Kind: "notion_row", Title: "Expired", Meta: map[string]any{"Deadline": "2026-01-01"}},
		{ExternalID: "row:open", Kind: "notion_row", Title: "Go intern", URL: "https://sdo.example/row",
			Meta: map[string]any{"Deadline": "2026-12-20", "links": []string{"https://jobs.example/apply?a=1&b=2"}}},
		{ExternalID: "C1:1", Kind: "slack_message", Parent: "#channel-a", Title: "Hackathon",
			Body: "From: SDO\nHackathon 18+ register at https://hack.example/reg by Dec 5"},
		{ExternalID: "C1:2", Kind: "slack_message", Title: "Lunch?", Body: "who wants lunch"},
	}}
	if _, err := st.SaveRun(ctx, "test", time.Now(), res, nil, nil); err != nil {
		t.Fatal(err)
	}
	svc := &Service{DB: st.DB(), AdultFrom: "2027-03-01",
		Now: func() time.Time { return time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC) }}
	p, err := svc.Pending(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	if p.AutoSkipped != 2 || p.Remaining != 3 || len(p.Items) != 3 {
		t.Fatalf("auto-skip: %+v", p)
	}
	byTitle := map[string]PendingItem{}
	for _, it := range p.Items {
		byTitle[it.Title] = it
	}
	return svc, byTitle
}

func ref(it PendingItem) []SourceRef { return []SourceRef{{it.RawItemID, it.ContentHash}} }
func score(n int) *int               { return &n }

func problems(t *testing.T, err error) string {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want ValidationError, got %v", err)
	}
	return strings.Join(ve.Problems, " | ")
}

func TestValidateListsAllProblems(t *testing.T) {
	in := SaveInput{Type: "party", Title: "x", Deadline: "5 Dec", Link: "javascript:alert(1)", FitScore: score(150)}
	got := strings.Join(in.Validate(), " | ")
	for _, want := range []string{"sources", "type", "title", "deadline", "link", "fit_score", "fit_reasons"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing problem about %s in %q", want, got)
		}
	}
}

func TestSaveRejectsInventedLinkAndStaleHash(t *testing.T) {
	svc, items := setup(t)
	it := items["Go intern"]
	_, err := svc.Save(ctx, SaveInput{Sources: []SourceRef{{it.RawItemID, "stale"}}, Title: "Go стажування", Type: "internship",
		Link: "https://evil.example/phish", FitScore: score(90), FitReasons: []string{"Go"}})
	got := problems(t, err)
	if !strings.Contains(got, "changed since you read it") || !strings.Contains(got, "link: copy it") {
		t.Fatalf("problems = %s", got)
	}
}

func TestSaveCreateUpdateAndTop(t *testing.T) {
	svc, items := setup(t)
	it := items["Go intern"]
	// Link from meta links, with "&" (Notion JSON stores it escaped).
	r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Go стажування", Org: "ACME", Type: "internship",
		Deadline: "2026-12-20", Link: "https://jobs.example/apply?a=1&b=2", FitScore: score(90), FitReasons: []string{"Go backend"}})
	if err != nil || !r.Created {
		t.Fatalf("save: %+v %v", r, err)
	}
	// Same item again without opportunity_id: updates the same card.
	// An update replaces the whole card, so the AI sends every field again.
	r2, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Go стажування v2", Type: "internship",
		Deadline: "2026-12-20", FitScore: score(85), FitReasons: []string{"Go"}})
	if err != nil || r2.Created || r2.OpportunityID != r.OpportunityID {
		t.Fatalf("update: %+v %v", r2, err)
	}
	p, _ := svc.Pending(ctx, 50)
	if p.Remaining != 2 {
		t.Fatalf("saved item must leave pending, remaining %d", p.Remaining)
	}
	top, err := svc.Top(ctx, 3, 0, false)
	if err != nil || len(top) != 1 || top[0].Title != "Go стажування v2" || top[0].Status != "new" || *top[0].DaysLeft != 24 {
		t.Fatalf("top: %+v %v", top, err)
	}
	if len(top[0].SourceURLs) != 1 {
		t.Fatalf("source urls: %v", top[0].SourceURLs)
	}
	// Skipped cards leave the top; skipping needs a reason.
	if err := svc.SetStatus(ctx, r.OpportunityID, "skipped", ""); err == nil {
		t.Fatal("skipped without reason must fail")
	}
	if err := svc.SetStatus(ctx, r.OpportunityID, "skipped", "не Go"); err != nil {
		t.Fatal(err)
	}
	if top, _ := svc.Top(ctx, 3, 0, false); len(top) != 0 {
		t.Fatalf("skipped card still in top: %+v", top)
	}
}

func TestAgeRuleCapsFit(t *testing.T) {
	svc, items := setup(t)
	it := items["Hackathon"]
	r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Хакатон", Type: "event", Deadline: "2026-12-05",
		Link: "https://hack.example/reg", MinAge: 18, FitScore: score(80), FitReasons: []string{"AI"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.FitScore != AgeCap || len(r.Notes) != 2 { // hackathon boost, then the age cap
		t.Fatalf("age rule: %+v", r)
	}
	top, _ := svc.Top(ctx, 1, 0, false)
	if !strings.Contains(strings.Join(top[0].Missing, ";"), "age 18+") {
		t.Fatalf("missing = %v", top[0].Missing)
	}
	// Deadline after the 18th birthday: no cap.
	if note, capped := svc.ageRule(18, "2027-04-01"); capped {
		t.Fatalf("should not cap: %s", note)
	}
	if _, capped := svc.ageRule(21, "2027-04-01"); !capped {
		t.Fatal("21+ must still cap")
	}
}

func TestSkipAndUpcoming(t *testing.T) {
	svc, items := setup(t)
	if err := svc.Skip(ctx, items["Lunch?"].RawItemID, items["Lunch?"].ContentHash, "не можливість: чат"); err != nil {
		t.Fatal(err)
	}
	it := items["Hackathon"]
	r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Хакатон", Type: "event", Deadline: "2026-12-01",
		FitScore: score(70), FitReasons: []string{"AI"}})
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.Upcoming(ctx, 7)
	if err != nil || len(up) != 1 || up[0].ReminderDue != "7d" {
		t.Fatalf("upcoming: %+v %v", up, err)
	}
	if err := svc.MarkReminded(ctx, r.OpportunityID, "7d"); err != nil {
		t.Fatal(err)
	}
	if up, _ := svc.Upcoming(ctx, 7); up[0].ReminderDue != "" {
		t.Fatalf("7d reminder sent twice: %+v", up[0])
	}
	if _, err := svc.AddFeedback(ctx, r.OpportunityID, "good_pick", "так"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddFeedback(ctx, 999, "note", "x"); err == nil {
		t.Fatal("feedback for missing card must fail")
	}
}

func TestPastDeadlineMinFitShownStats(t *testing.T) {
	svc, items := setup(t)
	it := items["Go intern"]
	_, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Старе", Type: "job", Deadline: "2026-11-20",
		FitScore: score(50), FitReasons: []string{"x"}})
	if !strings.Contains(problems(t, err), "skip_item") {
		t.Fatalf("past deadline must point to skip_item: %v", err)
	}
	r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Низький fit", Type: "job", FitScore: score(16), FitReasons: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if top, _ := svc.Top(ctx, 10, 0, false); len(top) != 1 {
		t.Fatal("min_fit 0 must show low-fit cards")
	}
	if top, _ := svc.Top(ctx, 10, 20, false); len(top) != 0 {
		t.Fatal("min_fit 20 must hide fit 16")
	}
	if n, err := svc.MarkShown(ctx, []int64{r.OpportunityID, r.OpportunityID, 999}); err != nil || n != 1 {
		t.Fatalf("mark shown: %d %v", n, err)
	}
	svc.SetStatus(ctx, r.OpportunityID, "applied", "")
	svc.LogToolCall(ctx, "save_opportunity", false, time.Millisecond, "invalid input")
	st, err := svc.Stats(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	// Card created "now" (real clock) but Stats uses the fixed clock; check the parts that do not depend on it.
	if st.Shown != 1 || st.SaveErrors != 1 || st.Backlog != 2 || len(st.Sources) != 1 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestDuplicateCheckedByCode(t *testing.T) {
	svc, items := setup(t)
	if _, err := svc.Save(ctx, SaveInput{Sources: ref(items["Go intern"]), Title: "PM Mission від RetroStyle Games", Type: "event",
		FitScore: score(20), FitReasons: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	in := SaveInput{Sources: ref(items["Hackathon"]), Title: "PM mission від RetroStyle games!", Type: "event",
		FitScore: score(20), FitReasons: []string{"x"}}
	if got := problems(t, func() error { _, err := svc.Save(ctx, in); return err }()); !strings.Contains(got, "duplicate of opportunity") {
		t.Fatalf("problems = %s", got)
	}
	in.NotDuplicate = true
	if _, err := svc.Save(ctx, in); err != nil {
		t.Fatalf("not_duplicate must allow it: %v", err)
	}
	if _, err := svc.AddFeedback(ctx, 0, "note", "менше хакатонів"); err != nil {
		t.Fatal(err)
	}
	if fb, err := svc.RecentFeedback(ctx, 30); err != nil || len(fb) != 1 {
		t.Fatalf("feedback: %+v %v", fb, err)
	}
}

func TestFreshInProgressLater(t *testing.T) {
	svc, items := setup(t)
	a, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Go intern"]), Title: "Картка А", Type: "job", FitScore: score(60), FitReasons: []string{"x"}})
	b, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Hackathon"]), Title: "Картка Б", Type: "event", FitScore: score(55), FitReasons: []string{"x"}})
	if f, _ := svc.Top(ctx, 10, 0, true); len(f) != 2 {
		t.Fatalf("fresh before digest: %d", len(f))
	}
	svc.MarkShown(ctx, []int64{a.OpportunityID, b.OpportunityID})
	if f, _ := svc.Top(ctx, 10, 0, true); len(f) != 0 {
		t.Fatalf("shown cards must not repeat: %d", len(f))
	}
	svc.SetStatus(ctx, a.OpportunityID, "interested", "")
	if p, _ := svc.InProgress(ctx); len(p) != 1 || p[0].ID != a.OpportunityID {
		t.Fatalf("in progress: %+v", p)
	}
	if err := svc.Later(ctx, b.OpportunityID); err != nil {
		t.Fatal(err)
	}
	if f, _ := svc.Top(ctx, 10, 0, true); len(f) != 1 || f[0].ID != b.OpportunityID {
		t.Fatalf("later must bring the card back: %+v", f)
	}
}

func TestDigestSlots(t *testing.T) {
	svc, _ := setup(t)
	at := func(d, h int) { svc.Now = func() time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.Local) } }
	check := func(wantKey string, wantDue bool) {
		t.Helper()
		st, _ := svc.DigestStatus(ctx)
		if st.SlotKey != wantKey || st.Due != wantDue {
			t.Fatalf("want %s due=%v, got %+v", wantKey, wantDue, st)
		}
	}
	at(26, 1) // 01:00 -> yesterday's evening
	check("2026-11-25/evening", true)
	svc.DigestSent(ctx)
	check("2026-11-25/evening", false)
	at(26, 9)
	check("2026-11-26/morning", true)
	svc.DigestSent(ctx)
	at(26, 14)
	check("2026-11-26/morning", false)
	at(26, 19)
	check("2026-11-26/evening", true)
}

func TestEventTimeSavedAndValidated(t *testing.T) {
	bad := SaveInput{EventStart: "12.12 19:00", EventEnd: "21:00"}
	if got := strings.Join(bad.Validate(), " | "); !strings.Contains(got, "event_start") {
		t.Fatalf("bad event_start accepted: %q", got)
	}
	endOnly := SaveInput{EventEnd: "21:00"}
	if got := strings.Join(endOnly.Validate(), " | "); !strings.Contains(got, "event_end") {
		t.Fatalf("event_end without start accepted: %q", got)
	}
	svc, items := setup(t)
	it := items["Go intern"]
	r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Зустріч з випускниками", Type: "event",
		EventStart: "2026-12-12 19:00", EventEnd: "21:00", FitScore: score(70), FitReasons: []string{"нетворкінг"}})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := svc.Cards(ctx, r.OpportunityID)
	if err != nil || len(cs) != 1 || cs[0].EventStart != "2026-12-12 19:00" || cs[0].EventEnd != "21:00" {
		t.Fatalf("cards = %+v, %v", cs, err)
	}
}
