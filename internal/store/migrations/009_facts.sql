-- 009_facts: plain facts the LLM extracts from a post, used as model features (2026-12-11).
-- The LLM states facts; whether the owner wants the card is decided by the model (ml/).
-- NULL = the post does not say.
ALTER TABLE opportunities ADD COLUMN paid TEXT CHECK (paid IN ('yes', 'no'));
ALTER TABLE opportunities ADD COLUMN min_year INTEGER CHECK (min_year BETWEEN 1 AND 6); -- lowest year of study allowed
ALTER TABLE opportunities ADD COLUMN language TEXT CHECK (language IN ('uk', 'en', 'both'));
ALTER TABLE opportunities ADD COLUMN effort TEXT CHECK (effort IN ('one_time', 'part_time', 'full_time'));
ALTER TABLE opportunities ADD COLUMN tags TEXT; -- JSON array of short lowercase topics: ["go", "ai", "finance"]
