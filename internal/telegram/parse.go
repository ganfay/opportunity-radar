package telegram

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Action is one "#id status [reason]" line.
type Action struct {
	IDs []int64
	// Status is an opps status, or a bot action:
	//   "later"  show again in the next digest
	//   "remind" schedule a reminder (Reason = when: "10.12", "завтра", "через 2 дні" or empty)
	//   "age_ok" the age limit does not apply to me
	Status string
	Reason string
}

// Note is free text: about one card (OpportunityID != 0) or general.
type Note struct {
	OpportunityID int64
	Text          string
}

type Parsed struct {
	Command string // "/top", "/stats", "/help", "/start" or ""
	Actions []Action
	Notes   []Note
}

// keywords: checked in order, so "не цікаво" wins over "цікаво".
var keywords = []struct{ word, status string }{
	{"не цікаво", "skipped"}, {"нецікаво", "skipped"}, {"не підходить", "skipped"},
	{"пропускаю", "skipped"}, {"пропуск", "skipped"}, {"skipped", "skipped"}, {"skip", "skipped"},
	{"цікавить", "interested"}, {"цікаво", "interested"}, {"interested", "interested"}, {"+", "interested"},
	{"вік ок", "age_ok"}, {"вік норм", "age_ok"}, {"вік не проблема", "age_ok"}, {"age ok", "age_ok"},
	{"подаюсь", "applying"}, {"подаюся", "applying"}, {"подаю", "applying"}, {"applying", "applying"},
	{"зареєструюсь", "applying"}, {"зареєструюся", "applying"}, {"реєструюсь", "applying"}, {"реєструюся", "applying"},
	{"зареєструвалася", "applied"}, {"зареєструвалась", "applied"}, {"зареєструвався", "applied"},
	{"записалася", "applied"}, {"записалась", "applied"}, {"записався", "applied"},
	{"пізніше", "later"}, {"later", "later"},
	{"нагадай", "remind"}, {"нагадати", "remind"}, {"remind", "remind"},
	{"їду", "applied"}, {"йду", "applied"}, {"беру участь", "applied"},
	{"подала", "applied"}, {"подав", "applied"}, {"подано", "applied"}, {"applied", "applied"},
	{"прийняли", "accepted"}, {"взяли", "accepted"}, {"accepted", "accepted"},
	{"відмовили", "rejected"}, {"відмова", "rejected"}, {"rejected", "rejected"},
	{"бачив", "seen"}, {"seen", "seen"},
}

var idsLine = regexp.MustCompile(`^((?:#\d+[\s,;]*)+)(.*)$`)
var idRe = regexp.MustCompile(`#(\d+)`)

// Parse reads a message. Lines that start with #id are actions (or notes about
// that card when no status word follows); other lines form one general note.
func Parse(text string) Parsed {
	var p Parsed
	var free []string
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if i == 0 && strings.HasPrefix(line, "/") {
			cmd := strings.Fields(line)[0]
			cmd, _, _ = strings.Cut(cmd, "@") // /top@radar_bot
			p.Command = strings.ToLower(cmd)
			continue
		}
		m := idsLine.FindStringSubmatch(line)
		if m == nil {
			free = append(free, line)
			continue
		}
		var ids []int64
		for _, x := range idRe.FindAllStringSubmatch(m[1], -1) {
			if id, err := strconv.ParseInt(x[1], 10, 64); err == nil {
				ids = append(ids, id)
			}
		}
		rest := strings.TrimSpace(m[2])
		// "нагадай" anywhere in the line ("#29 окей, зареєструюсь, нагадай") always
		// schedules a reminder, on top of whatever else the line says.
		remind, hint := findRemind(rest)
		if status, reason, ok := matchStatus(rest); ok {
			p.Actions = append(p.Actions, Action{IDs: ids, Status: status, Reason: reason})
			if remind && status != "remind" {
				p.Actions = append(p.Actions, Action{IDs: ids, Status: "remind", Reason: hint})
			}
			continue
		}
		if remind {
			p.Actions = append(p.Actions, Action{IDs: ids, Status: "remind", Reason: hint})
		}
		if rest == "" {
			free = append(free, line)
			continue
		}
		for _, id := range ids {
			p.Notes = append(p.Notes, Note{OpportunityID: id, Text: rest})
		}
	}
	if len(free) > 0 {
		p.Notes = append(p.Notes, Note{Text: strings.Join(free, "\n")})
	}
	return p
}

func matchStatus(rest string) (status, reason string, ok bool) {
	low := strings.ToLower(rest)
	for _, k := range keywords {
		if !strings.HasPrefix(low, k.word) {
			continue
		}
		after := rest[len(k.word):] // same byte length: ToLower keeps Cyrillic/ASCII sizes here
		if r := []rune(after); len(r) > 0 && (unicode.IsLetter(r[0]) || unicode.IsDigit(r[0])) {
			continue // "цікавий" is not "цікаво"
		}
		reason = strings.TrimSpace(strings.TrimLeft(after, " :—–-,.;"))
		return k.status, reason, true
	}
	return "", "", false
}

var remindWord = regexp.MustCompile(`(?i)нагада(?:й|ти)`)

// findRemind reports whether the text asks for a reminder and returns what
// follows the word (the "when" hint).
func findRemind(text string) (bool, string) {
	loc := remindWord.FindStringIndex(text)
	if loc == nil {
		return false, ""
	}
	return true, strings.TrimSpace(strings.TrimLeft(text[loc[1]:], " :—–-,."))
}
