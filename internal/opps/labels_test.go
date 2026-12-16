package opps

import "testing"

func TestLabelFor(t *testing.T) {
	cases := []struct {
		status, reason string
		label          int
		ok             bool
	}{
		{"interested", "", 1, true},
		{"applied", "", 1, true},
		{"rejected", "", 1, true}, // applied and got rejected: still wanted to see it
		{"skipped", "не цікаво", 0, true},
		{"skipped", "не мій профіль", 0, true},
		{"skipped", "вік / умови", 0, true},
		{"skipped", "не встигаю на жаль", 1, true}, // topic is right, no time
		{"skipped", "нема часу", 1, true},
		{"skipped", "мене цікавить, але не встигаю", 1, true},
		{"skipped", "для мене цікаво, але нема часу", 1, true},
		{"skipped", "мене не цікавить", 0, true},
		{"skipped", "нема бажання брати участь", 0, true},
		{"skipped", "немає сенсу брати участь", 0, true},
		{"skipped", "взагалі цікава штука але немаю зараз вільного часу", 1, true},
		{"skipped", "не встигаю але цікаво", 1, true},
		{"skipped", "нема часу + не прям шоб так цікаво", 0, true}, // the topic is not interesting: wins over "no time"
		{"skipped", "взнав детальніше і поняв шо нецікаво буде", 0, true},
		{"skipped", "вже зробив", 1, true},
		{"skipped", "вже", 1, true},
		{"skipped", "дубль #3", 0, false},
		{"skipped", "source: auto: fit < 15", 0, false}, // code, not the owner
		{"skipped", "source: вакансію закрито", 0, false},
		{"new", "later", 1, true},
		{"new", "", 0, false},
		{"seen", "", 0, false},
	}
	for _, c := range cases {
		l, ok := LabelFor(c.status, c.reason)
		if ok != c.ok || (ok && l != c.label) {
			t.Errorf("LabelFor(%q, %q) = %d, %v; want %d, %v", c.status, c.reason, l, ok, c.label, c.ok)
		}
	}
}

func TestLabelsFromStatusBackfillAndQueue(t *testing.T) {
	svc, items := setup(t)
	go1, err := svc.Save(ctx, SaveInput{Sources: ref(items["Go intern"]), Title: "Go стажування", Type: "internship",
		Deadline: "2026-12-20", FitScore: score(90), FitReasons: []string{"Go"}})
	if err != nil {
		t.Fatal(err)
	}
	hack, err := svc.Save(ctx, SaveInput{Sources: ref(items["Hackathon"]), Title: "Хакатон", Type: "event",
		Deadline: "2026-12-05", FitScore: score(60), FitReasons: []string{"команда"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Skip(ctx, items["Lunch?"].RawItemID, items["Lunch?"].ContentHash, "не можливість: чат"); err != nil {
		t.Fatal(err)
	}

	// History written before labels existed: backfill must turn it into labels.
	if _, err := svc.DB.ExecContext(ctx, `INSERT INTO status_events (opportunity_id, status, reason, created_at)
		VALUES (?, 'interested', NULL, '2026-11-20T10:00:00Z'), (?, 'skipped', 'source: auto: fit < 15', '2026-11-21T10:00:00Z')`,
		go1.OpportunityID, go1.OpportunityID); err != nil {
		t.Fatal(err)
	}
	n, err := svc.BackfillLabels(ctx)
	if err != nil || n != 1 {
		t.Fatalf("backfill = %d, %v; want 1 (the auto skip is not a label, the interest is)", n, err)
	}
	if n, _ := svc.BackfillLabels(ctx); n != 0 {
		t.Fatalf("second backfill = %d, want 0", n)
	}

	// The queue: the unlabeled card first, then the post the AI threw away.
	task, err := svc.NextToLabel(ctx)
	if err != nil || task.Card == nil || task.Card.ID != hack.OpportunityID || task.Remaining != 2 {
		t.Fatalf("first task: %+v %v", task, err)
	}
	// A status change from the bot labels the card at once.
	if err := svc.SetStatus(ctx, hack.OpportunityID, "skipped", "не мій профіль"); err != nil {
		t.Fatal(err)
	}
	task, err = svc.NextToLabel(ctx)
	if err != nil || task.Raw == nil || task.Raw.ID != items["Lunch?"].RawItemID || task.Remaining != 1 {
		t.Fatalf("raw task: %+v %v", task, err)
	}
	rawID := task.Raw.ID
	if err := svc.SetLabel(ctx, 0, rawID, nil); err != nil { // "не знаю"
		t.Fatal(err)
	}
	if task, _ = svc.NextToLabel(ctx); task.Card != nil || task.Raw != nil || task.Remaining != 0 {
		t.Fatalf("queue should be empty: %+v", task)
	}

	// The newest label wins: the owner changed their mind about the hackathon.
	one := 1
	if err := svc.SetLabel(ctx, hack.OpportunityID, 0, &one); err != nil {
		t.Fatal(err)
	}
	c, err := svc.LabelCounts(ctx)
	if err != nil || c != (LabelCounts{Items: 3, Positive: 2, Negative: 0, Unsure: 1}) {
		t.Fatalf("counts = %+v %v", c, err)
	}
	if err := svc.SetLabel(ctx, hack.OpportunityID, rawID, &one); err == nil {
		t.Fatal("card and raw item together must be refused")
	}
}

func TestPickFreshByModel(t *testing.T) {
	svc, items := setup(t)
	save := func(it PendingItem, title string, fit int) int64 {
		r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: title, Type: "event", Deadline: "2026-12-20",
			FitScore: score(fit), FitReasons: []string{"x"}, NotDuplicate: true})
		if err != nil {
			t.Fatal(err)
		}
		return r.OpportunityID
	}
	if _, err := svc.DB.ExecContext(ctx, `INSERT INTO ml_runs (model_version, n_labels, threshold, metrics, created_at)
		VALUES ('v1', 50, 0.3, '{}', '2026-11-26T09:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	hi := save(items["Go intern"], "Go стажування", 5)    // low fit, but the model wants it; no auto-skip with a model
	lo := save(items["Hackathon"], "Хакатон", 90)         // high fit, model says no
	nos := save(items["Lunch?"], "Не оцінена картка", 40) // no score yet: falls back to fit
	for id, p := range map[int64]float64{hi: 0.8, lo: 0.1} {
		if _, err := svc.DB.ExecContext(ctx, `INSERT INTO ml_scores (opportunity_id, p, model_version, scored_at) VALUES (?, ?, 'v1', 'x')`, id, p); err != nil {
			t.Fatal(err)
		}
	}
	mp, err := svc.PickFresh(ctx, Policy{UseModel: true, Threshold: 0.3}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(mp.Show) != 2 || mp.Show[0].ID != hi || mp.Show[1].ID != nos {
		t.Fatalf("show = %+v", mp.Show)
	}
	if len(mp.Explore) != 1 || mp.Explore[0].ID != lo || mp.Hidden != 0 {
		t.Fatalf("explore = %+v, hidden %d", mp.Explore, mp.Hidden)
	}
}

func TestHiddenForReview(t *testing.T) {
	svc, items := setup(t)
	var ids []int64
	for _, it := range []PendingItem{items["Go intern"], items["Hackathon"], items["Lunch?"]} {
		r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Картка " + it.Title, Type: "event",
			FitScore: score(50), FitReasons: []string{"x"}, NotDuplicate: true})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.OpportunityID)
	}
	for i, p := range []float64{0.25, 0.1, 0.9} { // two hidden (< 0.3), one shown
		if _, err := svc.DB.ExecContext(ctx, `INSERT INTO ml_scores (opportunity_id, p, model_version, scored_at) VALUES (?, ?, 'v', 'x')`, ids[i], p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.HiddenForReview(ctx, Policy{UseModel: true, Threshold: 0.3}, 7, 5, nil)
	if err != nil || len(got) != 2 || got[0].ID != ids[0] || got[1].ID != ids[1] {
		t.Fatalf("review = %+v %v (want the two hidden, closest call first)", got, err)
	}
	if got, _ := svc.HiddenForReview(ctx, Policy{UseModel: true, Threshold: 0.3}, 7, 5, []int64{ids[0]}); len(got) != 1 || got[0].ID != ids[1] {
		t.Fatalf("exclude: %+v", got)
	}
}

func TestPickFreshRuleModeAndLater(t *testing.T) {
	svc, items := setup(t)
	save := func(it PendingItem, title string, fit int) int64 {
		r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: title, Type: "event", Deadline: "2026-12-20",
			FitScore: score(fit), FitReasons: []string{"x"}, NotDuplicate: true})
		if err != nil {
			t.Fatal(err)
		}
		return r.OpportunityID
	}
	// a run without mode "model" (failed the honest check, or an old run): the rule hides
	if _, err := svc.DB.ExecContext(ctx, `INSERT INTO ml_runs (model_version, n_labels, threshold, metrics, created_at)
		VALUES ('v1', 50, 0.3, '{"mode":"rule"}', '2026-11-26T09:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	run, err := svc.LatestMLRun(ctx)
	if err != nil || run.UsesModel() {
		t.Fatalf("run %+v %v: want rule mode", run, err)
	}
	pol := PolicyOf(run)
	low := save(items["Go intern"], "Низький fit", 5)
	high := save(items["Hackathon"], "Хакатон", 60)
	for id, p := range map[int64]float64{low: 0.9, high: 0.05} {
		if _, err := svc.DB.ExecContext(ctx, `INSERT INTO ml_scores (opportunity_id, p, model_version, scored_at) VALUES (?, ?, 'v1', 'x')`, id, p); err != nil {
			t.Fatal(err)
		}
	}
	mp, err := svc.PickFresh(ctx, pol, nil)
	if err != nil || len(mp.Show) != 1 || mp.Show[0].ID != high || len(mp.Explore) != 1 || mp.Explore[0].ID != low {
		t.Fatalf("rule mode: show %+v explore %+v %v", mp.Show, mp.Explore, err)
	}
	// shown, then "#id пізніше": it must come back as fresh (the later label does not hide it)
	if _, err := svc.MarkShown(ctx, []int64{high}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Later(ctx, high); err != nil {
		t.Fatal(err)
	}
	if mp, _ = svc.PickFresh(ctx, pol, nil); len(mp.Show) != 1 || mp.Show[0].ID != high {
		t.Fatalf("after later: show %+v", mp.Show)
	}
	// answered in /label: no longer fresh
	zero := 0
	if err := svc.SetLabel(ctx, high, 0, &zero); err != nil {
		t.Fatal(err)
	}
	if mp, _ = svc.PickFresh(ctx, pol, nil); len(mp.Show) != 0 {
		t.Fatalf("after /label: show %+v", mp.Show)
	}
}

func TestSeveralCardsFromOnePost(t *testing.T) {
	svc, items := setup(t)
	it := items["Hackathon"]
	a, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Хакатон з AI", Type: "event",
		FitScore: score(70), FitReasons: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	// another opportunity from the same post: not_duplicate adds a second card
	b, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Стипендія для учасників", Type: "grant",
		FitScore: score(60), FitReasons: []string{"x"}, NotDuplicate: true})
	if err != nil || !b.Created || b.OpportunityID == a.OpportunityID {
		t.Fatalf("second card: %+v %v", b, err)
	}
	// updating the first by its id keeps the second
	if _, err := svc.Save(ctx, SaveInput{OpportunityID: a.OpportunityID, Sources: ref(it), Title: "Хакатон з AI (оновлено)",
		Type: "event", FitScore: score(70), FitReasons: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	// with two cards, a save without opportunity_id cannot guess which one: refused
	if _, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Щось третє", Type: "event",
		FitScore: score(60), FitReasons: []string{"x"}}); err == nil {
		t.Fatal("want a validation error that names both cards")
	}
	cs, err := svc.Cards(ctx, b.OpportunityID)
	if err != nil || len(cs) != 1 || cs[0].Title != "Стипендія для учасників" {
		t.Fatalf("second card overwritten: %+v %v", cs, err)
	}
}

func TestFitFloorFollowsUpdates(t *testing.T) {
	svc, items := setup(t)
	it := items["Go intern"]
	r, err := svc.Save(ctx, SaveInput{Sources: ref(it), Title: "Go стажування", Type: "job",
		FitScore: score(5), FitReasons: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	status := func() string {
		var st string
		_ = svc.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_status WHERE opportunity_id = ?`, r.OpportunityID).Scan(&st)
		return st
	}
	if status() != "skipped" {
		t.Fatalf("fit 5: status %q, want skipped", status())
	}
	if _, err := svc.Save(ctx, SaveInput{OpportunityID: r.OpportunityID, Sources: ref(it), Title: "Go стажування",
		Type: "job", FitScore: score(80), FitReasons: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	if status() != "new" {
		t.Fatalf("re-scored 80: status %q, want new", status())
	}
}

func TestStrongCardsFirst(t *testing.T) {
	cs := []Card{{ID: 1, Type: "event", FitScore: 40, P: 0.9}, {ID: 2, Type: "grant", FitScore: 20, P: 0.2},
		{ID: 3, Type: "event", FitScore: 50, P: 0.5}, {ID: 4, Type: "job", FitScore: 49, P: -1}}
	rank(cs)
	for i, want := range []int64{3, 2, 1, 4} {
		if cs[i].ID != want {
			t.Fatalf("order %+v", cs)
		}
	}
}
