# opportunity-radar

AI radar of KSE opportunities (internships, grants, events, jobs, practice) for one student.
North Star: real applications per month, not "how many found".

## Status (2026-11-25, week 1)

- [x] Agreed design: Go, SQLite, secrets outside git
- [x] Notion collector (KSE Student Development Office): `Можливості`, `Jobs for Students` (database), `Студентська практика`
- [ ] Slack collector (session token `xoxc` + cookie `d`, read-only)
- [ ] AI normalizer → opportunity cards, daily digest, statuses from chat (MCP for Antigravity)
- [ ] Alerts delivered to Telegram (now: exit code 2 + `runs.alerts`)

## Run

```bash
go build -o radar ./cmd/radar
./radar collect notion     # fetch, diff by hash, store
./radar runs               # source health
./radar items -n 20        # newest items
```

DB: `~/.local/share/opportunity-radar/radar.db` (override with `-db` or `RADAR_DB`).
Exit code `2` = alert: a source failed or a watched part returned 0 items.

## How it works

```
collectors (no AI) ──► raw_items (UNIQUE source+external_id, content_hash)
                          │  pending = normalized_hash ≠ content_hash
                          ▼
normalizer (AI, Antigravity via MCP, JSON validated by code) ──► opportunities
                          ▼
matcher (fit 0–100) ──► digest top-3 ──► status_events / feedback / reminders_sent
```

### Notion collector

The SDO site is a public Notion page. Instead of a headless browser it uses the JSON API
that the page itself calls (`/api/v3/loadCachedPageChunkV2`, `queryCollection`,
`syncRecordValuesMain`). It is unofficial, so a layout change must be loud, not silent:
every watched part (`<page>/sections`, `Jobs for Students/rows`) is counted and 0 → alert.

- Free-text pages are split into **sections** at `header`/`sub_header` blocks; one section = one item.
- Database rows are items; the full description of a row is fetched **only** when the row is
  new or edited (`last_edited_time`) and not `Closed`. First run ≈ 10 s, next runs ≈ 3 s.
- Diff = `sha256(kind, title, url, body, meta)`. Edit time is not in the hash.
- Items that disappear get `gone_at`, but only after a healthy run (a broken run never wipes data).
- Requests are spaced 350 ms apart with a custom User-Agent (Cloudflare blocks default ones and bursts).

### Secrets

Never in git, never in logs. Planned: `~/.config/opportunity-radar/secrets.env`, the program refuses
to start if its permissions are wider than `0600`. Notion needs no secrets.

### Security

Source text is data only. The AI step has no tools besides the radar MCP, and code validates its JSON
(`CHECK` constraints in the schema are the last line of defense).
