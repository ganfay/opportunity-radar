// Package gmail reads opportunity mail from the student's KSE inbox (read-only).
// Only mail from KSE senders in the last days is taken; the AI normalizer decides
// what is an opportunity, like with Slack posts.
package gmail

import (
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/ganfay/opportunity-radar/internal/collector"
	"github.com/ganfay/opportunity-radar/internal/google"
)

// DefaultQuery: senders from the domain (if any), last 3 days, not sent by the
// student, without study routine (Moodle reminders, homework deadlines, calendar
// invitations): those are never opportunities, so they are cut here instead of
// costing AI tokens.
func DefaultQuery(domain string) string {
	q := baseQuery
	if domain != "" {
		q = "from:" + domain + " " + q
	}
	return q
}

const baseQuery = `newer_than:3d -from:me -in:chats ` +
	`-subject:"Moodle-Reminder" -subject:"Термін виконання" -subject:"Прострочено" ` +
	`-subject:"Підтвердження подання" -subject:"Ви повинні виконати" ` +
	`-subject:"Invitation:" -subject:"Updated invitation" -subject:"Accepted:" -subject:"Declined:" ` +
	`-subject:"Canceled event" -subject:"дав відгук на результати" -subject:"Новий вміст" -subject:"Відкривається о"`

const (
	maxMessages = 60
	maxBody     = 8000
	api         = "https://gmail.googleapis.com/gmail/v1/users/me/messages"
)

type Collector struct {
	G     *google.Client
	Query string
	Log   func(string, ...any)
}

func (c *Collector) Name() string { return "gmail" }

type part struct {
	MimeType string `json:"mimeType"`
	Headers  []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"headers"`
	Body struct {
		Data string `json:"data"`
	} `json:"body"`
	Parts []part `json:"parts"`
}

type message struct {
	ID           string   `json:"id"`
	ThreadID     string   `json:"threadId"`
	LabelIDs     []string `json:"labelIds"`
	InternalDate string   `json:"internalDate"`
	Payload      part     `json:"payload"`
}

func (c *Collector) Collect(ctx context.Context, _ collector.Prior) (collector.Result, error) {
	q := c.Query
	if q == "" {
		q = DefaultQuery(c.G.Domain)
	}
	res := collector.Result{Counts: map[string]int{}}
	var list struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	if err := c.G.Get(ctx, api+"?"+url.Values{"q": {q}, "maxResults": {fmt.Sprint(maxMessages)}}.Encode(), &list); err != nil {
		return res, err
	}
	for _, m := range list.Messages {
		// Known mail is fetched again on purpose: the run must report everything it
		// sees, or a quiet day with only old mail looks like a broken source.
		var msg message
		if err := c.G.Get(ctx, api+"/"+m.ID+"?format=full", &msg); err != nil {
			res.Warnings = append(res.Warnings, "gmail: message "+m.ID+": "+err.Error())
			continue
		}
		res.Items = append(res.Items, toItem(msg))
		res.Counts["mail"]++
	}
	return res, nil
}

func header(p part, name string) string {
	for _, h := range p.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

func decode(s string) string {
	b, err := base64.URLEncoding.DecodeString(s)
	if err != nil {
		b, _ = base64.RawURLEncoding.DecodeString(s)
	}
	return string(b)
}

// text finds the best body: text/plain first, else text/html without tags.
func text(p part) (plain, htm string) {
	switch {
	case p.MimeType == "text/plain" && p.Body.Data != "":
		return decode(p.Body.Data), ""
	case p.MimeType == "text/html" && p.Body.Data != "":
		return "", decode(p.Body.Data)
	}
	for _, sp := range p.Parts {
		pl, h := text(sp)
		if plain == "" {
			plain = pl
		}
		if htm == "" {
			htm = h
		}
	}
	return plain, htm
}

var (
	reTags   = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>|<[^>]+>`)
	reLinks  = regexp.MustCompile(`(?i)<a\s[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	reBlank  = regexp.MustCompile(`[ \t\r]+`)
	reBlanks = regexp.MustCompile(`\n{3,}`)
)

func htmlToText(h string) string {
	h = reLinks.ReplaceAllString(h, "$2 ($1)") // keep links: forms are often only behind a button
	h = strings.NewReplacer("<br>", "\n", "<br/>", "\n", "<br />", "\n", "</p>", "\n", "</div>", "\n", "</li>", "\n", "</tr>", "\n").Replace(h)
	h = html.UnescapeString(reTags.ReplaceAllString(h, ""))
	return h
}

func clean(s string) string {
	s = reBlank.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	s = reBlanks.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	if r := []rune(strings.TrimSpace(s)); len(r) > maxBody {
		return string(r[:maxBody]) + "\n…"
	}
	return strings.TrimSpace(s)
}

func toItem(m message) collector.Item {
	plain, htm := text(m.Payload)
	body := plain
	if strings.TrimSpace(body) == "" {
		body = htmlToText(htm)
	}
	from := header(m.Payload, "From")
	date := ""
	var ms int64
	if _, err := fmt.Sscan(m.InternalDate, &ms); err == nil {
		date = time.UnixMilli(ms).Format(time.RFC3339)
	}
	return collector.Item{
		ExternalID: m.ID,
		Kind:       "gmail_message",
		Parent:     from,
		URL:        "https://mail.google.com/mail/#all/" + m.ThreadID,
		Title:      header(m.Payload, "Subject"),
		Body:       clean(body),
		Meta:       map[string]any{"from": from, "date": date},
		Version:    m.ID,
	}
}
