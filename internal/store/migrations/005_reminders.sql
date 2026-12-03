-- 005_reminders: real reminders ("#29 нагадай"), the AI's own fit before code rules,
-- and a manual age override ("#19 вік ок") (2026-12-03).
CREATE TABLE reminders (
    id             INTEGER PRIMARY KEY,
    opportunity_id INTEGER NOT NULL REFERENCES opportunities (id) ON DELETE CASCADE,
    remind_on      TEXT    NOT NULL, -- YYYY-MM-DD, local date
    created_at     TEXT    NOT NULL,
    sent_at        TEXT              -- NULL = still pending
);
CREATE INDEX reminders_pending ON reminders (sent_at, remind_on);

ALTER TABLE opportunities ADD COLUMN fit_ai INTEGER;                 -- score the AI gave, before age cap / boosts
ALTER TABLE opportunities ADD COLUMN age_ok INTEGER NOT NULL DEFAULT 0; -- student said the age limit does not apply
