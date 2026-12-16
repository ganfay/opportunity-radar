package opps

import (
	"strings"
	"testing"
	"time"
)

func TestRemindDate(t *testing.T) {
	today := time.Date(2026, 11, 27, 15, 0, 0, 0, time.Local)
	cases := []struct{ deadline, hint, want string }{
		{"2026-12-08", "", "2026-12-05"},              // near: 3 days before
		{"2026-12-12", "", "2026-12-05"},              // 2 weeks or more: a week before
		{"2027-02-28", "", "2027-01-29"},              // far (MELICA): a month before, not 3 days
		{"2026-12-12", "через місяць", "2026-12-27"},  // a month, as asked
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
		{"2026-12-12", "ще раз пізніше", "2026-12-05"}, // unknown words: default rule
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
	svc, items := setup(t)
	add := func(title, deadline string) int64 {
		r, err := svc.Save(ctx, SaveInput{Sources: ref(items["Go intern"]), Title: title, Type: "event",
			Deadline: deadline, FitScore: score(60), FitReasons: []string{"x"}, NotDuplicate: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.SetStatus(ctx, r.OpportunityID, "interested", ""); err != nil {
			t.Fatal(err)
		}
		return r.OpportunityID
	}
	urgent := add("Хакатон скоро", "2026-12-01")
	near := add("Конкурс за два тижні", "2026-12-15")
	far := add("Стажування на літо", "2027-06-01")
	none := add("Менторство без дати", "")
	on := func(y, m, d int) map[int64]bool {
		svc.Now = func() time.Time { return time.Date(y, time.Month(m), d, 10, 0, 0, 0, time.Local) }
		res, err := svc.InProgressFocus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[int64]bool{}
		for _, c := range res.Cards {
			got[c.ID] = true
		}
		return got
	}
	check := func(name string, got map[int64]bool, want ...int64) {
		t.Helper()
		ok := len(got) == len(want)
		for _, id := range want {
			ok = ok && got[id]
		}
		if !ok {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
	check("Thu: answered today, nothing urgent", on(2026, 11, 26))
	check("Sat: 3 days left", on(2026, 11, 28), urgent)
	check("Mon of an odd week (49): near deadlines only", on(2026, 11, 30), urgent, near)
	check("Mon of an even week (48): everything", on(2026, 11, 23), urgent, near, far, none)
	turns := ""
	for _, d := range [][3]int{{2026, 12, 21}, {2026, 12, 28}, {2027, 1, 4}, {2027, 1, 11}} {
		turns += map[bool]string{true: "y", false: "n"}[on(d[0], d[1], d[2])[none]]
	}
	if turns != "ynyn" {
		t.Errorf("every second Monday must not break at New Year: %s", turns)
	}
	svc.Now = func() time.Time { return time.Date(2026, 11, 22, 10, 0, 0, 0, time.Local) }
	for id, when := range map[int64]string{far: "через 2 тижні", near: "10.12", urgent: "01.12"} {
		if _, err := svc.Remind(ctx, id, when); err != nil {
			t.Fatal(err)
		}
	}
	check("snoozed cards stay away, even on Monday", on(2026, 11, 23), none)
	check("urgent wins over snoozed", on(2026, 11, 28), urgent)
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
