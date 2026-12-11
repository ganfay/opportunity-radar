package opps

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Two digests per day, local time:
//
//	morning 08:00-18:00  full digest
//	evening 18:00-08:00  short: only what is new since the morning; nothing new -> no message
//
// A run at 01:00 belongs to the previous day's evening slot.
const (
	MorningHour = 8
	EveningHour = 18
)

type DigestStatus struct {
	Slot     string `json:"slot"`      // "morning" or "evening"
	SlotKey  string `json:"slot_key"`  // e.g. "2026-11-26/evening"
	LastSent string `json:"last_sent"` // slot key of the last delivered digest
	Due      bool   `json:"due"`
	Now      string `json:"now_local"`
}

func (s *Service) slot() (key, name string) {
	now := s.now().Local()
	// the radar day starts at 08:00 local: before that it is still yesterday. Calendar
	// arithmetic, not now.Add(-8h): on DST change days 8 real hours are 7 or 9 on the clock.
	day := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, now.Location())
	if now.Hour() < MorningHour {
		day = day.AddDate(0, 0, -1)
	}
	name = "morning"
	if h := now.Hour(); h >= EveningHour || h < MorningHour {
		name = "evening"
	}
	return day.Format(dateLayout) + "/" + name, name
}

// DigestStatus says whether the digest for the current slot still has to be sent.
func (s *Service) DigestStatus(ctx context.Context) (DigestStatus, error) {
	key, name := s.slot()
	st := DigestStatus{Slot: name, SlotKey: key, Now: s.now().Local().Format("2006-01-02 15:04")}
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = 'last_digest_slot'`).Scan(&st.LastSent)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	st.Due = st.LastSent != key
	return st, nil
}

// DigestSent closes the current slot (also when the evening had nothing to send).
func (s *Service) DigestSent(ctx context.Context) (DigestStatus, error) {
	key, _ := s.slot()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO kv (key, value) VALUES ('last_digest_slot', ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key); err != nil {
		return DigestStatus{}, err
	}
	return s.DigestStatus(ctx)
}
