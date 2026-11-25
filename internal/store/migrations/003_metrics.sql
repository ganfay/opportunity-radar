-- 003_metrics: data for `radar stats` (2026-11-26).

-- Every MCP tool call: how often the AI sends bad input, how slow tools are.
-- error holds the validation message only (ids and field names, no post text).
CREATE TABLE tool_calls (
    id     INTEGER PRIMARY KEY,
    tool   TEXT    NOT NULL,
    ok     INTEGER NOT NULL,
    ms     INTEGER NOT NULL,
    error  TEXT,
    at     TEXT    NOT NULL
);
CREATE INDEX tool_calls_at ON tool_calls (at);

-- Cards that went out in a digest (funnel: shown -> interested -> applied).
CREATE TABLE digest_shown (
    opportunity_id INTEGER NOT NULL REFERENCES opportunities (id) ON DELETE CASCADE,
    shown_on       TEXT    NOT NULL, -- YYYY-MM-DD
    PRIMARY KEY (opportunity_id, shown_on)
);
