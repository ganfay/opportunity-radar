-- Google Calendar event for the card's deadline (KSE calendar), created when the
-- student taps "Так" or "Може". NULL = no event.
ALTER TABLE opportunities ADD COLUMN calendar_event_id TEXT;
