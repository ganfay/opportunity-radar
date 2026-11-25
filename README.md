# opportunity-radar

AI radar of KSE opportunities (internships, grants, events, jobs, practice) for one student.
North Star: real applications per month, not "how many found".

## Status (2026-11-25, week 1)

- [x] Agreed design: Go, SQLite, secrets outside git
- [x] Notion collector (KSE Student Development Office): `Можливості`, `Jobs for Students` (database), `Студентська практика`
- [x] Slack collector (session token `xoxc` + cookie `d`, read-only) — live: 6 channels, 131 messages in 14 days
- [ ] AI normalizer → opportunity cards, daily digest, statuses from chat (MCP for Antigravity)
- [ ] Alerts delivered to Telegram (now: exit code 2 + `runs.alerts`)

## Run

```bash
go build -o radar ./cmd/radar
./radar collect notion     # fetch, diff by hash, store
./radar collect all        # notion + slack (slack failing never blocks notion)
./radar slack channels     # check session, list channels (★ = watched)
./radar secrets init|check # create 0600 template / show which keys are set (never values)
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

### Slack collector (plan B)

The workspace is at its 10/10 app limit, so it uses the browser session: token `xoxc-…` + cookie `d`.

- **Read-only by construction**: the client has an allowlist (`auth.test`, `conversations.list`,
  `conversations.history`, `users.info`); any other method is refused before the network.
  `conversations.history` does not change read state, so channels never get marked as read.
- Every run re-reads the last 14 days of the watched channels (default `channel-a`, `students`, `general`, `event`,
  `channel-b`, `channel-c`; override with `RADAR_SLACK_CHANNELS=a,b`). No cursor state;
  the content hash finds new/edited messages. Slack runs are not snapshots, so nothing is marked gone.
- Unchanged messages reuse the stored body, so user names are resolved only for new messages.
- Dead session (`invalid_auth` etc.) → alert "log in again"; missing channel → alert; 0 messages in
  all channels → alert. One quiet channel is not an alert.
- 1.2 s between calls (history is Slack tier 3, ~50/min).

### Secrets

`~/.config/opportunity-radar/secrets.env` (or `$RADAR_SECRETS`). The program refuses to read it if the
mode is wider than `0600`. `secrets.Secret` prints as `***` in `fmt`/JSON, errors name keys but never
values. Notion needs no secrets.

### Security

Source text is data only. The AI step has no tools besides the radar MCP, and code validates its JSON
(`CHECK` constraints in the schema are the last line of defense).
