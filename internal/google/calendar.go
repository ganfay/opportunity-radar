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

// Event is a timed event (Kyiv time): Start "YYYY-MM-DD HH:MM", End "HH:MM" (empty = 1 hour).
type Event struct {
	Title, Start, End, Description string
}

// AddEvent creates a timed event with pop-ups a day and an hour before.
func (c *Client) AddEvent(ctx context.Context, e Event) (string, error) {
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		return "", err
	}
	start, err := time.ParseInLocation("2006-01-02 15:04", e.Start, kyiv)
	if err != nil {
		return "", err
	}
	end := start.Add(time.Hour)
	if t, err := time.ParseInLocation("2006-01-02 15:04", start.Format("2006-01-02")+" "+e.End, kyiv); err == nil && t.After(start) {
		end = t
	}
	ev := map[string]any{
		"summary":     e.Title,
		"description": e.Description,
		"start":       map[string]string{"dateTime": start.Format(time.RFC3339), "timeZone": "Europe/Kyiv"},
		"end":         map[string]string{"dateTime": end.Format(time.RFC3339), "timeZone": "Europe/Kyiv"},
		"colorId":     "11",
		"reminders": map[string]any{"useDefault": false, "overrides": []map[string]any{
			{"method": "popup", "minutes": 24 * 60},
			{"method": "popup", "minutes": 60},
		}},
	}
	var out struct {
		ID string `json:"id"`
	}
	err = c.Do(ctx, http.MethodPost, eventsURL, ev, &out)
	return out.ID, err
}
