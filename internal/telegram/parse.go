package telegram

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Action is one "#id status [reason]" line.
type Action struct {
	IDs    []int64
	Status string // opps status, or "later" (show again in the next digest)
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
	{"подаюсь", "applying"}, {"подаюся", "applying"}, {"подаю", "applying"}, {"applying", "applying"},
	{"зареєструвалася", "applied"}, {"зареєструвалась", "applied"}, {"зареєструвався", "applied"},
	{"записалася", "applied"}, {"записалась", "applied"}, {"записався", "applied"},
	{"пізніше", "later"}, {"нагадай", "later"}, {"later", "later"},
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
		if status, reason, ok := matchStatus(rest); ok {
			p.Actions = append(p.Actions, Action{IDs: ids, Status: status, Reason: reason})
			continue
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
