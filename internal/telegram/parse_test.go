package telegram

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	p := Parse("#22 цікаво\n#9 Подав\n#7 пропуск: треба 3 курс\n#3 #23 пропуск — дубль\n#30 це онлайн?\nскидай менше хакатонів\n#5 цікавий але далеко\n#8 +")
	want := []Action{
		{IDs: []int64{22}, Status: "interested"},
		{IDs: []int64{9}, Status: "applied"},
		{IDs: []int64{7}, Status: "skipped", Reason: "треба 3 курс"},
		{IDs: []int64{3, 23}, Status: "skipped", Reason: "дубль"},
		{IDs: []int64{8}, Status: "interested"},
	}
	if !reflect.DeepEqual(p.Actions, want) {
		t.Fatalf("actions:\n%+v\nwant\n%+v", p.Actions, want)
	}
	wantNotes := []Note{{30, "це онлайн?"}, {5, "цікавий але далеко"}, {0, "скидай менше хакатонів"}}
	if !reflect.DeepEqual(p.Notes, wantNotes) {
		t.Fatalf("notes: %+v", p.Notes)
	}
}

func TestParseCommandsAndNegation(t *testing.T) {
	if p := Parse("/top@radar_bot"); p.Command != "/top" {
		t.Fatalf("command = %q", p.Command)
	}
	if p := Parse("#4 не цікаво, бо офлайн"); len(p.Actions) != 1 || p.Actions[0].Status != "skipped" || p.Actions[0].Reason != "бо офлайн" {
		t.Fatalf("negation: %+v", p.Actions)
	}
	if p := Parse("#12 зареєструвався\n#13 пізніше"); p.Actions[0].Status != "applied" || p.Actions[1].Status != "later" {
		t.Fatalf("registration/later: %+v", p.Actions)
	}
	if p := Parse("#11 пропуск"); p.Actions[0].Reason != "" {
		t.Fatal("reason must be empty so sync can ask for it")
	}
	if p := Parse("у мене 2 питання #5"); len(p.Actions) != 0 || len(p.Notes) != 1 {
		t.Fatalf("#id not at line start is free text: %+v", p)
	}
}

func TestChunks(t *testing.T) {
	s := ""
	for i := 0; i < 300; i++ {
		s += "рядок номер десять\n"
	}
	parts := chunks(s, 4000)
	if len(parts) != 2 || parts[0]+parts[1] != s {
		t.Fatalf("chunks: %d", len(parts))
	}
}

// Real messages from the chat (26.11–30.11.2026).
func TestParseRealReplies(t *testing.T) {
	p := Parse("#29 окей супер зареєструюсь нагадай")
	if len(p.Actions) != 1 || p.Actions[0].Status != "remind" || len(p.Notes) != 1 {
		t.Fatalf("'нагадай' inside a sentence: %+v", p)
	}
	p = Parse("#29 зареєструюсь, нагадай 10.12")
	want := []Action{{IDs: []int64{29}, Status: "applying", Reason: "нагадай 10.12"}, {IDs: []int64{29}, Status: "remind", Reason: "10.12"}}
	if !reflect.DeepEqual(p.Actions, want) {
		t.Fatalf("register + remind: %+v", p.Actions)
	}
	if p := Parse("#29 нагадай"); len(p.Actions) != 1 || p.Actions[0].Status != "remind" {
		t.Fatalf("plain remind: %+v", p.Actions)
	}
	if p := Parse("#19 їду"); p.Actions[0].Status != "applied" {
		t.Fatalf("їду: %+v", p.Actions)
	}
	if p := Parse("#19 вік ок, там можна до 18"); p.Actions[0].Status != "age_ok" {
		t.Fatalf("вік ок: %+v", p.Actions)
	}
	if p := Parse("#24 пізніше"); p.Actions[0].Status != "later" {
		t.Fatal("пізніше keeps its meaning: back in the next digest")
	}
}
