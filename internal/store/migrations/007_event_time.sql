-- When the event itself happens (Kyiv time), if the source gives an exact time:
-- event_start "YYYY-MM-DD HH:MM", event_end "HH:MM" (same day). Such cards go to
-- the calendar as a timed event instead of an all-day deadline.
ALTER TABLE opportunities ADD COLUMN event_start TEXT;
ALTER TABLE opportunities ADD COLUMN event_end TEXT;
