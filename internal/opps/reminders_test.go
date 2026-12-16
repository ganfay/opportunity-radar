package opps

import (
	"strings"
	"testing"
	"time"
)

func TestRemindDate(t *testing.T) {
	today := time.Date(2026, 11, 27, 15, 0, 0, 0, time.Local)
	cases := []struct{ deadline, hint, want string }{
		{"2026-12-12", "", "2026-12-09"},              // 3 days before the deadline (#29 ICPC)
		{"2026-11-29", "", "2026-11-28"},              // deadline too close: tomorrow
		{"2026-11-27", "", "2026-11-27"},              // deadline today: today
		{"", "", "2026-11-30"},                        // no deadline: in 3 days
		{"2026-12-12", "10.12", "2026-12-10"},         // explicit date
		{"", "05.01", "2027-01-05"},                   // a date already past this year = next year
		{"2026-12-12", "завтра", "2026-11-28"},        // tomorrow
		{"2026-12-12", "через 2 дні", "2026-11-29"},   // in N days
		{"2026-12-12", "через 2 тижні", "2026-12-11"}, // in N weeks (not the default rule)
		{"2026-12-12", "через 2 тижні (більше не згадуй поки 2 тижні не пройде)", "2026-12-11"},
		{"", "через тиждень", "2026-12-04"}, // one week, no number
		{"", "3 тижнів", "2026-12-18"},
		{"2026-12-12", "ще раз пізніше", "2026-12-09"}, // unknown words: default rule
	}
	for _, c := range cases {
		if got := RemindDate(today, c.deadline, c.hint); got != c.want {
			t.Errorf("RemindDate(%q, %q) = %s, want %s", c.deadline, c.hint, got, c.want)
		}
	}
}

func TestRemindersFireOnceAndCancel(t *testing.T) {
	svc, items := setup(t) // clock: 2026-11-26
	a, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Go intern"]), Title: "Волонтерство на ICPC", Type: "event",
		Deadline: "2026-11-30", FitScore: score(55), FitReasons: []string{"x"}})
	b, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Hackathon"]), Title: "Менторство GMI", Type: "other",
		FitScore: score(75), FitReasons: []string{"x"}})
	on, err := svc.Remind(ctx, a.OpportunityID, "")
	if err != nil || on != "2026-11-27" {
		t.Fatalf("remind a: %s %v", on, err)
	}
	if _, err := svc.Remind(ctx, b.OpportunityID, "завтра"); err != nil {
		t.Fatal(err)
	}
	if on, _ := svc.Remind(ctx, a.OpportunityID, "28.11"); on != "2026-11-28" {
		t.Fatalf("a second 'нагадай' must move the reminder, got %s", on)
	}
	if due, _ := svc.DueReminders(ctx); len(due) != 0 {
		t.Fatalf("nothing is due today: %+v", due)
	}
	svc.Now = func() time.Time { return time.Date(2026, 11, 28, 10, 0, 0, 0, time.Local) }
	svc.SetStatus(ctx, b.OpportunityID, "applied", "") // applied: its reminder is cancelled
	due, err := svc.DueReminders(ctx)
	if err != nil || len(due) != 1 || due[0].Card.ID != a.OpportunityID {
		t.Fatalf("due: %+v %v", due, err)
	}
	if err := svc.MarkReminderSent(ctx, due[0].ReminderID); err != nil {
		t.Fatal(err)
	}
	if due, _ := svc.DueReminders(ctx); len(due) != 0 {
		t.Fatalf("a reminder must fire once: %+v", due)
	}
	if _, err := svc.Remind(ctx, 999, ""); err == nil {
		t.Fatal("remind for a missing card must fail")
	}
}

func TestAgeOKLiftsCap(t *testing.T) {
	svc, items := setup(t)
	r, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Hackathon"]), Title: "DeepTech-хакатон Ideas Shield", Type: "event",
		Deadline: "2026-12-02", Link: "https://hack.example/reg", MinAge: 18, FitScore: score(60), FitReasons: []string{"AI"}})
	if r.FitScore != AgeCap {
		t.Fatalf("capped first: %+v", r)
	}
	restored, err := svc.AgeOK(ctx, r.OpportunityID)
	if err != nil || !restored {
		t.Fatalf("age ok: %v %v", restored, err)
	}
	c, _ := svc.cards(ctx, `WHERE o.id = ?`, r.OpportunityID)
	if c[0].FitScore != 75 || strings.Contains(strings.Join(c[0].Missing, ";"), "age ") {
		t.Fatalf("after age ok: fit %d missing %v (want 60 + hackathon boost 15)", c[0].FitScore, c[0].Missing)
	}
	// A later update by the AI must not cap it again.
	upd, err := svc.Save(ctx, SaveInput{OpportunityID: r.OpportunityID, Sources: ref(items["Hackathon"]), Title: "DeepTech-хакатон Ideas Shield",
		Type: "event", Deadline: "2026-12-02", Link: "https://hack.example/reg", MinAge: 18, FitScore: score(60), FitReasons: []string{"AI"}})
	if err != nil || upd.FitScore != 75 {
		t.Fatalf("update after age ok: %+v %v", upd, err)
	}
}

func TestFitFloorAndBoost(t *testing.T) {
	svc, items := setup(t)
	low, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Go intern"]), Title: "Помічник юриста з податкового права", Type: "job",
		FitScore: score(5), FitReasons: []string{"не IT"}})
	if top, _ := svc.Top(ctx, 10, 0, false); len(top) != 0 {
		t.Fatalf("fit 5 must be hidden: %+v", top)
	}
	if len(low.Notes) != 1 {
		t.Fatalf("notes: %v", low.Notes)
	}
	st, _ := svc.Stats(ctx, 30)
	if st.SkippedByYou != 0 {
		t.Fatal("auto-hidden cards are not skipped by the student")
	}
	hack, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Hackathon"]), Title: "Winter Omics Hackathon", Type: "event",
		FitScore: score(90), FitReasons: []string{"AI/ML"}})
	if hack.FitScore != 100 {
		t.Fatalf("boost is capped at 100: %d", hack.FitScore)
	}
}

func TestInProgressFocus(t *testing.T) {
	svc, items := setup(t) // Thursday 2026-11-26
	soon, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Go intern"]), Title: "Хакатон із біоінформатики", Type: "event",
		Deadline: "2026-12-01", FitScore: score(60), FitReasons: []string{"x"}})
	far, _ := svc.Save(ctx, SaveInput{Sources: ref(items["Hackathon"]), Title: "Netflix Software Engineer Intern", Type: "internship",
		FitScore: score(45), FitReasons: []string{"x"}})
	svc.SetStatus(ctx, soon.OpportunityID, "interested", "")
	svc.SetStatus(ctx, far.OpportunityID, "interested", "")
	// Status events use the real clock in stamp(); move the service clock 5 days later.
	svc.Now = func() time.Time { return time.Now().AddDate(0, 0, 5) }
	for svc.now().Weekday() == time.Monday {
		next := svc.now().AddDate(0, 0, 1)
		svc.Now = func() time.Time { return next }
	}
	res, err := svc.InProgressFocus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// "soon" deadline is relative to the fixed date, so only check the no-deadline card is held back.
	for _, c := range res.Cards {
		if c.ID == far.OpportunityID {
			t.Fatalf("no deadline, no recent change, not Monday: must be hidden: %+v", res)
		}
	}
	if res.Hidden < 1 {
		t.Fatalf("hidden: %+v", res)
	}
}

func TestDuplicateFuzzy(t *testing.T) {
	a, b := titleTokens("Підтвердження державного гранту в Дії (1 курс)"), titleTokens("Підтвердження державного гранту в «Дії» (1-й курс)")
	if similarity(a, b) < 0.6 {
		t.Fatalf("same Дія grant: %.2f", similarity(a, b))
	}
	x, y := titleTokens("RPA Developer (UiPath) у Credit Agricole Bank"), titleTokens("Statistical Reporting Analyst у Credit Agricole Bank")
	if similarity(x, y) >= 0.4 {
		t.Fatalf("different jobs at one bank: %.2f", similarity(x, y))
	}
	if similarity(titleTokens("Картка А"), titleTokens("Картка Б")) != 0 {
		t.Fatal("short titles are not compared")
	}
}
