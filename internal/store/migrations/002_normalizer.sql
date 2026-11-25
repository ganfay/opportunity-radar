-- 002_normalizer: fields the AI normalizer (MCP) needs (2026-11-26).

-- Why an item was skipped ("auto: closed in source", "not an opportunity: chat about lunch").
ALTER TABLE raw_items ADD COLUMN normalize_note TEXT;

-- Minimum age from the announcement (0 = none). The age rule in code uses it.
ALTER TABLE opportunities ADD COLUMN min_age INTEGER CHECK (min_age BETWEEN 0 AND 99);
ALTER TABLE opportunities ADD COLUMN format TEXT CHECK (format IN ('remote', 'offline', 'hybrid'));

CREATE INDEX opportunity_sources_raw ON opportunity_sources (raw_item_id);
