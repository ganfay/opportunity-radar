// Package slack collects messages from KSE Slack channels with a browser
// session token (xoxc + cookie d). The workspace is at its 10-app limit, so a
// Slack App is impossible; this is plan B and it is strictly read-only.
package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ganfay/opportunity-radar/internal/secrets"
)

// readOnlyMethods is the full list of Slack API methods this program may call.
// Anything else (conversations.mark, chat.postMessage, ...) is refused in code,
// so a bug can never mark channels as read or post as the user.
var readOnlyMethods = map[string]bool{
	"auth.test":             true,
	"conversations.list":    true,
	"conversations.history": true,
	"users.info":            true,
}

// ErrAuth means the session is dead (logout, password change, expiry).
var ErrAuth = errors.New("slack session expired or invalid: log in to the Slack workspace in the browser and update SLACK_XOXC / SLACK_D_COOKIE")

type Client struct {
	BaseURL string // https://<workspace>.slack.com/api/
	Token   secrets.Secret
	Cookie  secrets.Secret // value of the `d` cookie, as the browser stores it
	HTTP    *http.Client
	MinGap  time.Duration
	FileGap time.Duration // pause before each file download
	last    time.Time

	testFiles string // tests: scheme://host that stands for files.slack.com
}

func NewClient(workspace string, token, cookie secrets.Secret) *Client {
	return &Client{
		BaseURL: "https://" + workspace + ".slack.com/api/",
		Token:   token,
		Cookie:  cookie,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		MinGap:  1200 * time.Millisecond, // history is tier 3 (~50/min); stay well below
		FileGap: 200 * time.Millisecond,
	}
}

type baseResp struct {
	OK       bool   `json:"ok"`
	Error    string `json:"error"`
	Metadata struct {
		NextCursor string `json:"next_cursor"`
	} `json:"response_metadata"`
}

// call does one API request. Errors carry the method and Slack's error code only:
// the token and cookie never appear in errors or logs.
func (c *Client) call(ctx context.Context, method string, params url.Values, out any) error {
	if !readOnlyMethods[method] {
		return fmt.Errorf("slack: method %q is not in the read-only allowlist", method)
	}
	form := url.Values{}
	for k, v := range params {
		form[k] = v
	}
	form.Set("token", c.Token.Value())

	for attempt := 0; ; attempt++ {
		if err := sleep(ctx, time.Until(c.last.Add(c.MinGap))); err != nil {
			return err
		}
		c.last = time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+method, strings.NewReader(form.Encode()))
		if err != nil {
			return fmt.Errorf("slack %s: build request failed", method)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Cookie", "d="+c.Cookie.Value())
		res, err := c.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt < 3 {
				continue
			}
			return fmt.Errorf("slack %s: network error", method) // *url.Error is safe, but keep it minimal
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 20<<20))
		res.Body.Close()
		if err != nil {
			return fmt.Errorf("slack %s: read body: %w", method, err)
		}
		if res.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			wait, _ := strconv.Atoi(res.Header.Get("Retry-After"))
			if err := sleep(ctx, time.Duration(max(wait, 1))*time.Second); err != nil {
				return err
			}
			continue
		}
		if res.StatusCode >= 500 && attempt < 3 {
			if err := sleep(ctx, time.Duration(1<<attempt)*time.Second); err != nil {
				return err
			}
			continue
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("slack %s: HTTP %d", method, res.StatusCode)
		}
		var base baseResp
		if err := json.Unmarshal(data, &base); err != nil {
			return fmt.Errorf("slack %s: response is not JSON", method)
		}
		if !base.OK {
			switch base.Error {
			case "invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive":
				return ErrAuth
			case "ratelimited":
				if attempt < 3 {
					if err := sleep(ctx, 5*time.Second); err != nil {
						return err
					}
					continue
				}
			}
			return fmt.Errorf("slack %s: %s", method, base.Error)
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("slack %s: decode: %w", method, err)
		}
		return nil
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// AuthTest checks the session and returns the team URL and user name.
func (c *Client) AuthTest(ctx context.Context) (teamURL, user string, err error) {
	var r struct {
		URL  string `json:"url"`
		User string `json:"user"`
	}
	err = c.call(ctx, "auth.test", nil, &r)
	return r.URL, r.User, err
}

type Channel struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IsMember   bool   `json:"is_member"`
	IsPrivate  bool   `json:"is_private"`
	NumMembers int    `json:"num_members"`
}

// Channels lists public channels (and private ones the user is in).
func (c *Client) Channels(ctx context.Context) ([]Channel, error) {
	var all []Channel
	cursor := ""
	for page := 0; page < 50; page++ {
		var r struct {
			baseResp
			Channels []Channel `json:"channels"`
		}
		p := url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"999"}}
		if cursor != "" {
			p.Set("cursor", cursor)
		}
		if err := c.call(ctx, "conversations.list", p, &r); err != nil {
			return nil, err
		}
		all = append(all, r.Channels...)
		if cursor = r.Metadata.NextCursor; cursor == "" {
			break
		}
	}
	return all, nil
}

// File is a file attached to a message. Slack makes the thumbnails itself; files that are
// not pictures (or were deleted) have none, except PDFs, which are not used here.
type File struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Title    string `json:"title"`
	Mimetype string `json:"mimetype"`
	Thumb960 string `json:"thumb_960"`
	Thumb720 string `json:"thumb_720"`
	Thumb480 string `json:"thumb_480"`
	Thumb360 string `json:"thumb_360"`
	Private  string `json:"url_private"`
}

// picture returns the best URL of a picture file ("" = not a picture).
func (f File) picture() string {
	if f.ID == "" || !strings.HasPrefix(f.Mimetype, "image/") {
		return ""
	}
	// Small pictures have no big thumbnail; the original is then small too.
	return firstNonEmpty(f.Thumb960, f.Thumb720, f.Thumb480, f.Thumb360, f.Private)
}

type Message struct {
	Type       string `json:"type"`
	Subtype    string `json:"subtype"`
	TS         string `json:"ts"`
	User       string `json:"user"`
	BotID      string `json:"bot_id"`
	Username   string `json:"username"`
	Text       string `json:"text"`
	ReplyCount int    `json:"reply_count"`
	ThreadTS   string `json:"thread_ts"`
	Edited     *struct {
		TS string `json:"ts"`
	} `json:"edited"`
	Files       []File `json:"files"`
	Attachments []struct {
		Title     string `json:"title"`
		TitleLink string `json:"title_link"`
		Text      string `json:"text"`
		Fallback  string `json:"fallback"`
	} `json:"attachments"`
}

// History returns top-level messages newer than oldest (unix seconds), newest first.
// conversations.history does not change read state.
func (c *Client) History(ctx context.Context, channelID string, oldest time.Time) ([]Message, error) {
	var all []Message
	cursor := ""
	for page := 0; page < 50; page++ {
		var r struct {
			baseResp
			Messages []Message `json:"messages"`
			HasMore  bool      `json:"has_more"`
		}
		p := url.Values{
			"channel": {channelID},
			"oldest":  {strconv.FormatInt(oldest.Unix(), 10)},
			"limit":   {"200"},
		}
		if cursor != "" {
			p.Set("cursor", cursor)
		}
		if err := c.call(ctx, "conversations.history", p, &r); err != nil {
			return nil, err
		}
		all = append(all, r.Messages...)
		if cursor = r.Metadata.NextCursor; cursor == "" || !r.HasMore {
			break
		}
	}
	return all, nil
}

// UserName resolves a user id to a display name ("" on failure: names are nice-to-have).
func (c *Client) UserName(ctx context.Context, id string) string {
	var r struct {
		User struct {
			Name     string `json:"name"`
			RealName string `json:"real_name"`
			Profile  struct {
				DisplayName string `json:"display_name"`
				RealName    string `json:"real_name"`
			} `json:"profile"`
		} `json:"user"`
	}
	if err := c.call(ctx, "users.info", url.Values{"user": {id}}, &r); err != nil {
		return ""
	}
	for _, n := range []string{r.User.Profile.RealName, r.User.RealName, r.User.Profile.DisplayName, r.User.Name} {
		if n != "" {
			return n
		}
	}
	return ""
}
