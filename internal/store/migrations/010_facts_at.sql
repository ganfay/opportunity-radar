-- 010_facts_at: when the facts (009) were filled. NULL = never: older cards get them
-- from the LLM through the cards_without_facts / set_facts MCP tools (2026-12-11).
ALTER TABLE opportunities ADD COLUMN facts_at TEXT;
