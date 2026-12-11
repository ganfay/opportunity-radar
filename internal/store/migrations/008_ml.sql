-- 008_ml: data for the ML model in ml/ (Python) (2026-12-11).
-- The question a label answers: "did the owner want to see this?" (not "will he apply").
-- Go writes labels; Python reads labels and writes ml_scores / ml_runs.

-- One row per answer. Append-only: the newest row for an item is its label.
-- An item is either a card (opportunity_id) or a raw post that never became a card
-- (raw_item_id), for checking what the AI filter threw away.
CREATE TABLE labels (
    id             INTEGER PRIMARY KEY,
    opportunity_id INTEGER REFERENCES opportunities (id) ON DELETE CASCADE,
    raw_item_id    INTEGER REFERENCES raw_items (id),
    label          INTEGER CHECK (label IN (0, 1)), -- NULL = "не знаю": out of training
    origin         TEXT    NOT NULL CHECK (origin IN ('backfill', 'status', 'label', 'explore', 'missed')),
    note           TEXT,
    created_at     TEXT    NOT NULL,
    CHECK ((opportunity_id IS NULL) <> (raw_item_id IS NULL))
);
CREATE INDEX labels_opp ON labels (opportunity_id);
CREATE INDEX labels_raw ON labels (raw_item_id);

-- The model's latest score per card (written by ml/train.py).
CREATE TABLE ml_scores (
    opportunity_id INTEGER PRIMARY KEY REFERENCES opportunities (id) ON DELETE CASCADE,
    p              REAL    NOT NULL CHECK (p BETWEEN 0 AND 1), -- P(the owner wants to see it)
    model_version  TEXT    NOT NULL,
    scored_at      TEXT    NOT NULL
);

-- One row per training run: threshold and metrics (JSON), so progress is visible.
CREATE TABLE ml_runs (
    id            INTEGER PRIMARY KEY,
    model_version TEXT    NOT NULL,
    n_labels      INTEGER NOT NULL,
    threshold     REAL,
    metrics       TEXT    NOT NULL, -- JSON
    created_at    TEXT    NOT NULL
);
