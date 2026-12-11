package slack

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ganfay/opportunity-radar/internal/collector"
)

// DefaultChannels: opportunity channels from the spec; confirm with `radar slack channels`.
var DefaultChannels = []string{"channel-a", "students", "general", "event", "channel-b", "channel-c", "channel-d"}

// Service messages that are never opportunities.
var skipSubtypes = map[string]bool{
	"channel_join": true, "channel_leave": true, "channel_topic": true, "channel_purpose": true,
	"channel_name": true, "channel_archive": true, "channel_unarchive": true, "pinned_item": true,
	"unpinned_item": true, "bot_add": true, "bot_remove": true, "group_join": true, "group_leave": true,
}

type Collector struct {
	Client    *Client
	Workspace string
	Channels  []string
	// Lookback: every run re-reads this window. Simple and idempotent (no cursor
	// state); edits inside the window are caught by the content hash.
	Lookback time.Duration
	Now      func() time.Time
	Log      func(format string, args ...any)

	users map[string]string
}

func (c *Collector) Name() string { return "slack" }

func (c *Collector) Collect(ctx context.Context, prior collector.Prior) (collector.Result, error) {
	res := collector.Result{Counts: map[string]int{}}
	if _, _, err := c.Client.AuthTest(ctx); err != nil {
		return res, err
	}
	all, err := c.Client.Channels(ctx)
	if err != nil {
		return res, err
	}
	byName := make(map[string]Channel, len(all))
	for _, ch := range all {
		byName[ch.Name] = ch
	}
	oldest := c.Now().Add(-c.Lookback)
	total := 0
	for _, name := range c.Channels {
		ch, ok := byName[strings.TrimPrefix(name, "#")]
		if !ok {
			res.Warnings = append(res.Warnings, fmt.Sprintf("slack: channel #%s not found (renamed? archived?)", name))
			continue
		}
		msgs, err := c.Client.History(ctx, ch.ID, oldest)
		if err != nil {
			return res, fmt.Errorf("#%s: %w", ch.Name, err)
		}
		n := 0
		for _, m := range msgs {
			it, ok := c.item(ctx, ch, m, prior)
			if ok {
				res.Items = append(res.Items, it)
				n++
			}
		}
		total += n
		c.Log("slack: #%s — %d messages in the last %s", ch.Name, n, c.Lookback)
	}
	// Per-channel zero is normal (quiet week); zero across all channels is not.
	res.Counts["all channels"] = total
	return res, nil
}

func (c *Collector) item(ctx context.Context, ch Channel, m Message, prior collector.Prior) (collector.Item, bool) {
	if m.Type != "message" || skipSubtypes[m.Subtype] {
		return collector.Item{}, false
	}
	id := ch.ID + ":" + m.TS
	version := m.TS
	if m.Edited != nil {
		version += "/" + m.Edited.TS
	}
	// Unchanged message: reuse the stored body, so we don't resolve user names again.
	var body string
	if pv, pbody, ok := prior.Lookup(id); ok && pv == version && pbody != "" {
		body = pbody
	} else {
		body = c.render(ctx, m)
	}
	if strings.TrimSpace(body) == "" {
		return collector.Item{}, false
	}

	var files []string
	for _, f := range m.Files {
		files = append(files, firstNonEmpty(f.Title, f.Name))
	}
	meta := map[string]any{
		"channel":   "#" + ch.Name,
		"posted_at": tsTime(m.TS).UTC().Format(time.RFC3339),
	}
	if links := linkRe.FindAllStringSubmatch(m.Text, -1); len(links) > 0 {
		var ls []string
		for _, l := range links {
			ls = append(ls, l[1])
		}
		meta["links"] = ls
	}
	if len(files) > 0 {
		meta["files"] = files
	}
	return collector.Item{
		ExternalID: id,
		Kind:       "slack_message",
		Parent:     "#" + ch.Name,
		URL:        fmt.Sprintf("https://%s.slack.com/archives/%s/p%s", c.Workspace, ch.ID, strings.ReplaceAll(m.TS, ".", "")),
		Title:      title(body),
		Body:       body,
		Meta:       meta,
		Version:    version,
	}, true
}

func (c *Collector) render(ctx context.Context, m Message) string {
	var sb strings.Builder
	author := firstNonEmpty(m.Username, c.userName(ctx, m.User), m.BotID)
	if author != "" {
		sb.WriteString("From: " + author + "\n")
	}
	sb.WriteString(c.plain(ctx, m.Text))
	for _, a := range m.Attachments {
		parts := []string{}
		if a.Title != "" {
			parts = append(parts, a.Title)
		}
		if a.TitleLink != "" {
			parts = append(parts, "<"+a.TitleLink+">")
		}
		if t := firstNonEmpty(a.Text, a.Fallback); t != "" {
			parts = append(parts, c.plain(ctx, t))
		}
		if len(parts) > 0 {
			sb.WriteString("\n[attachment] " + strings.Join(parts, " — "))
		}
	}
	for _, f := range m.Files {
		sb.WriteString("\n[file] " + firstNonEmpty(f.Title, f.Name))
	}
	return strings.TrimSpace(sb.String())
}

var (
	tokenRe = regexp.MustCompile(`<([^<>]+)>`)
	linkRe  = regexp.MustCompile(`<(https?://[^|>]+)(?:\|[^>]*)?>`)
)

// plain turns Slack mrkdwn into readable text: <url|label> → "label (url)",
// <@U1> → "@Name", <#C1|name> → "#name", <!here> → "@here".
func (c *Collector) plain(ctx context.Context, s string) string {
	s = tokenRe.ReplaceAllStringFunc(s, func(tok string) string {
		inner := tok[1 : len(tok)-1]
		target, label, _ := strings.Cut(inner, "|")
		switch {
		case strings.HasPrefix(target, "@"):
			if label != "" {
				return "@" + label
			}
			if n := c.userName(ctx, target[1:]); n != "" {
				return "@" + n
			}
			return "@user"
		case strings.HasPrefix(target, "#"):
			return "#" + firstNonEmpty(label, target[1:])
		case strings.HasPrefix(target, "!"):
			return "@" + strings.TrimPrefix(firstNonEmpty(label, target), "!")
		case label != "" && label != target:
			return label + " (" + target + ")"
		default:
			return target
		}
	})
	return html.UnescapeString(s)
}

func (c *Collector) userName(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	if c.users == nil {
		c.users = map[string]string{}
	}
	if n, ok := c.users[id]; ok {
		return n
	}
	n := c.Client.UserName(ctx, id)
	c.users[id] = n
	return n
}

func title(body string) string {
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "From: ") {
			continue
		}
		l = strings.Trim(l, "*_~ ")
		if utf8.RuneCountInString(l) > 120 {
			r := []rune(l)
			l = string(r[:117]) + "..."
		}
		return l
	}
	return "(no text)"
}

func tsTime(ts string) time.Time {
	sec, _, _ := strings.Cut(ts, ".")
	n, _ := strconv.ParseInt(sec, 10, 64)
	return time.Unix(n, 0)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
