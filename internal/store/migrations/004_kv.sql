-- 004_kv: small key-value state (Telegram update offset) (2026-11-26).
CREATE TABLE kv (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
