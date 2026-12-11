-- 011_label_review: a separate origin for the weekly "сховані — точно?" answers.
-- Those cards are the closest calls (highest P among hidden), not random like 🎲,
-- so they must not pass for an unbiased sample of what the filter hides.
-- SQLite cannot change a CHECK in place: rebuild the table.
CREATE TABLE labels_new (
    id             INTEGER PRIMARY KEY,
    opportunity_id INTEGER REFERENCES opportunities (id) ON DELETE CASCADE,
    raw_item_id    INTEGER REFERENCES raw_items (id),
    label          INTEGER CHECK (label IN (0, 1)), -- NULL = "не знаю": out of training
    origin         TEXT    NOT NULL CHECK (origin IN ('backfill', 'status', 'label', 'explore', 'review', 'missed')),
    note           TEXT,
    created_at     TEXT    NOT NULL,
    CHECK ((opportunity_id IS NULL) <> (raw_item_id IS NULL))
);
INSERT INTO labels_new SELECT id, opportunity_id, raw_item_id, label, origin, note, created_at FROM labels;
DROP TABLE labels;
ALTER TABLE labels_new RENAME TO labels;
CREATE INDEX labels_opp ON labels (opportunity_id);
CREATE INDEX labels_raw ON labels (raw_item_id);
