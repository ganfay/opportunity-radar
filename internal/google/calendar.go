package google

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

const eventsURL = "https://www.googleapis.com/calendar/v3/calendars/primary/events"

// Deadline is an all-day event on the deadline date, with pop-ups 3 days and
// 1 day before (at 09:00 the day before the event = 15h before midnight).
type Deadline struct {
	Title, Date, Description string // Date = YYYY-MM-DD
}

// AddDeadline creates the event in the primary (KSE) calendar and returns its id.
func (c *Client) AddDeadline(ctx context.Context, d Deadline) (string, error) {
	t, err := time.Parse("2006-01-02", d.Date)
	if err != nil {
		return "", err
	}
	ev := map[string]any{
		"summary":      d.Title,
		"description":  d.Description,
		"start":        map[string]string{"date": d.Date},
		"end":          map[string]string{"date": t.AddDate(0, 0, 1).Format("2006-01-02")},
		"transparency": "transparent", // a deadline does not make the student "busy"
		"colorId":      "11",          // red
		"reminders": map[string]any{"useDefault": false, "overrides": []map[string]any{
			{"method": "popup", "minutes": 3*24*60 - 9*60}, // 3 days before, 09:00
			{"method": "popup", "minutes": 15 * 60},        // the day before, 09:00
		}},
	}
	var out struct {
		ID string `json:"id"`
	}
	err = c.Do(ctx, http.MethodPost, eventsURL, ev, &out)
	return out.ID, err
}

// DeleteEvent removes an event; an already deleted one is not an error.
func (c *Client) DeleteEvent(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, eventsURL+"/"+url.PathEscape(id), nil, nil)
}
