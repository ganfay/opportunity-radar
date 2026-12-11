-- 001_init: agreed MVP schema (2026-11-25).
-- All timestamps are RFC3339 UTC text; dates (deadline) are YYYY-MM-DD.

-- One row per collector run. Source health and the "0 items" alert live here.
CREATE TABLE runs (
    id            INTEGER PRIMARY KEY,
    source        TEXT    NOT NULL,
    started_at    TEXT    NOT NULL,
    finished_at   TEXT    NOT NULL,
    items_seen    INTEGER NOT NULL DEFAULT 0,
    items_new     INTEGER NOT NULL DEFAULT 0,
    items_changed INTEGER NOT NULL DEFAULT 0,
    items_gone    INTEGER NOT NULL DEFAULT 0,
    ok            INTEGER NOT NULL DEFAULT 0, -- 1 = no error and no alerts
    error         TEXT,
    alerts        TEXT    NOT NULL DEFAULT '[]' -- JSON array of strings
);

-- What collectors saw, as is. No AI here.
CREATE TABLE raw_items (
    id              INTEGER PRIMARY KEY,
    source          TEXT NOT NULL,              -- notion | slack | moodle
    external_id     TEXT NOT NULL,              -- stable id inside the source
    kind            TEXT NOT NULL,              -- notion_row | notion_section | slack_message
    parent          TEXT NOT NULL DEFAULT '',   -- page / channel name
    url             TEXT NOT NULL DEFAULT '',
    title           TEXT NOT NULL DEFAULT '',
    body            TEXT NOT NULL DEFAULT '',
    meta            TEXT NOT NULL DEFAULT '{}', -- JSON: structured fields (deadline, type, links...)
    source_version  TEXT NOT NULL DEFAULT '',   -- e.g. Notion last_edited_time; lets us skip refetching
    content_hash    TEXT NOT NULL,              -- sha256 of title+url+body+meta
    first_seen_at   TEXT NOT NULL,
    last_seen_at    TEXT NOT NULL,
    last_changed_at TEXT NOT NULL,
    gone_at         TEXT,                       -- set when the item disappears from the source
    normalized_hash TEXT,                       -- content_hash the AI normalizer last processed
    UNIQUE (source, external_id)
);

-- Items the normalizer still has to look at (new or changed since last normalization).
CREATE INDEX raw_items_pending ON raw_items (source)
    WHERE normalized_hash IS NULL OR normalized_hash <> content_hash;

-- Opportunity cards produced by the AI normalizer (validated by code).
CREATE TABLE opportunities (
    id           INTEGER PRIMARY KEY,
    title        TEXT NOT NULL,
    org          TEXT,
    type         TEXT NOT NULL CHECK (type IN ('internship', 'grant', 'event', 'job', 'practice', 'other')),
    deadline     TEXT,
    requirements TEXT,
    link         TEXT,
    summary      TEXT,
    fit_score    INTEGER CHECK (fit_score BETWEEN 0 AND 100),
    fit_reasons  TEXT, -- JSON array
    missing      TEXT, -- JSON array: what the student lacks for this one
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);

-- One card can come from several raw items (same thing in Slack and Notion -> dedup merge).
CREATE TABLE opportunity_sources (
    opportunity_id INTEGER NOT NULL REFERENCES opportunities (id) ON DELETE CASCADE,
    raw_item_id    INTEGER NOT NULL REFERENCES raw_items (id),
    PRIMARY KEY (opportunity_id, raw_item_id)
);

-- Status history (event log). Current status = latest event, see view below.
CREATE TABLE status_events (
    id             INTEGER PRIMARY KEY,
    opportunity_id INTEGER NOT NULL REFERENCES opportunities (id) ON DELETE CASCADE,
    status         TEXT    NOT NULL CHECK (status IN
        ('new', 'seen', 'interested', 'skipped', 'applying', 'applied', 'accepted', 'rejected')),
    reason         TEXT,
    created_at     TEXT    NOT NULL,
    CHECK (status <> 'skipped' OR reason IS NOT NULL) -- skip reasons are training data
);

CREATE VIEW opportunity_status AS
SELECT opportunity_id, status, reason, created_at
FROM (SELECT *,
             ROW_NUMBER() OVER (PARTITION BY opportunity_id ORDER BY created_at DESC, id DESC) AS rn
      FROM status_events)
WHERE rn = 1;

CREATE TABLE feedback (
    id             INTEGER PRIMARY KEY,
    opportunity_id INTEGER REFERENCES opportunities (id) ON DELETE CASCADE,
    kind           TEXT NOT NULL CHECK (kind IN ('note', 'fit_wrong', 'good_pick', 'missed')),
    text           TEXT NOT NULL,
    created_at     TEXT NOT NULL
);

-- Deadline reminders already sent (idempotency: never remind twice).
CREATE TABLE reminders_sent (
    opportunity_id INTEGER NOT NULL REFERENCES opportunities (id) ON DELETE CASCADE,
    kind           TEXT    NOT NULL CHECK (kind IN ('7d', '2d')),
    sent_at        TEXT    NOT NULL,
    PRIMARY KEY (opportunity_id, kind)
);
