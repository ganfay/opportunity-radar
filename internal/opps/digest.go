package opps

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// DayStartHour: a "radar day" runs from 08:00 to 08:00 local time, so a run at
// 01:00 still belongs to yesterday and the morning digest is not skipped.
const DayStartHour = 8

type DigestStatus struct {
	RadarDay      string `json:"radar_day"`
	LastDigestDay string `json:"last_digest_day,omitempty"`
	Due           bool   `json:"due"`
	Now           string `json:"now_local"`
}

func (s *Service) radarDay() string {
	return s.now().Local().Add(-DayStartHour * time.Hour).Format(dateLayout)
}

// DigestStatus says whether today's digest still has to be sent.
func (s *Service) DigestStatus(ctx context.Context) (DigestStatus, error) {
	st := DigestStatus{RadarDay: s.radarDay(), Now: s.now().Local().Format("2006-01-02 15:04")}
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = 'last_digest_day'`).Scan(&st.LastDigestDay)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	st.Due = st.LastDigestDay != st.RadarDay
	return st, nil
}

// DigestSent records that the digest for the current radar day went out.
func (s *Service) DigestSent(ctx context.Context) (DigestStatus, error) {
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO kv (key, value) VALUES ('last_digest_day', ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, s.radarDay()); err != nil {
		return DigestStatus{}, err
	}
	return s.DigestStatus(ctx)
}
