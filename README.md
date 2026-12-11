# opportunity-radar

AI radar of KSE opportunities (internships, grants, events, jobs, practice) for one student.
North Star: real applications per month, not "how many found".

## Status (2026-12-11)

- [x] Agreed design: Go, SQLite, secrets outside git
- [x] Notion collector (KSE Student Development Office): `Можливості`, `Jobs for Students` (database), `Студентська практика`
- [x] Slack collector (session token `xoxc` + cookie `d`, read-only) — live: 6 channels, 131 messages in 14 days
- [x] MCP server `radar mcp`: tools for the AI normalizer, digest, statuses (validated by code)
- [x] Registered in Antigravity (`~/.gemini/config/mcp_config.json`) + Automation `Opportunity Radar Daily` (morning 08:00-18:00 full, evening 18:00-08:00 only new or nothing; gate in code: `digest_status` / `digest_sent`)
  (`~/.gemini/config/sidecars/opportunity-radar-daily/`): collect → normalize → Telegram digest, once a day
- [x] Statuses and feedback from Telegram replies: `radar tg serve` (systemd user service, long polling: answers in seconds)
- [x] Real reminders in code: `#29 нагадай` (3 days before the deadline, or `нагадай 10.12 / завтра / через 2 дні`)
- [x] Fit rules in code: hackathons +15, cards below 15 hidden at once, `#19 вік ок` lifts the age cap, fuzzy duplicate check
- [x] Alerts delivered to Telegram (⚠️ section of the daily digest)
- [x] Digest built by code (`radar digest send`), the AI writes only a short note (questions, alerts, one tip); Gemini runs hourly (collect + normalize), digest twice a day
- [x] Inline buttons: number → card → `Так / Може / Ні` (+ skip reason in one tap, `⏰ Нагадай`), the message is edited in place
- [x] KSE Gmail source (read-only, `gmail.readonly`, only `@example.edu` senders; study routine filtered in the query)
- [x] Google Calendar (KSE account): `Так` / `Може` add the deadline (all-day) or the event at its exact time (`event_start`), `Ні` removes it
- [x] First real win (03.12): card #9 Generation Forward Scholar → 100% financial aid from KSE
- [x] ML (`docs/ML_PLAN.md`, `ml/`): labels from every tap + `/label`; a Python model (TF-IDF + type + Gemini fit, logistic regression) picks the digest; threshold keeps recall 1.00 on held-out labels; 🎲 hidden cards with 👍/👎; nightly retrain (`radar-ml.timer`); `/ml` shows recall / precision / accuracy over time

## Run

```bash
go build -o radar ./cmd/radar
./radar collect notion     # fetch, diff by hash, store
./radar collect all        # notion + slack + gmail (one failing source never blocks the others)
./radar collect gmail      # KSE inbox only
./radar google login       # connect the KSE Google account (browser, once; mail read-only + calendar events)
./radar slack channels     # check session, list channels (★ = watched)
./radar secrets init|check # create 0600 template / show which keys are set (never values)
./radar runs               # source health
./radar items -n 20        # newest items
./radar top -n 10          # best open opportunity cards
./radar stats -days 30     # metrics: sources alive? funnel useful? AI quality?
./radar mcp                # MCP server on stdio (for Antigravity)
./radar tg sync            # read bot replies once: #22 цікаво, #7 пропуск: причина, #29 нагадай, free text, /top, /stats
./radar tg serve           # the same, always on (deploy/systemd/install.sh); never run both at once
./radar tg card 42         # send one card with its buttons
./radar tg preview "note"  # test the code-built digest (does not mark cards shown)
./radar digest send -note-file F  # the daily step: score new cards, build + send the digest (if the slot is due), mark shown, close slot
./radar digest show        # print the digest that would go out now (sends nothing)
./radar labels [backfill]  # ML labels: counts / turn history into labels
./radar ml train|score|eval  # Python model in ml/: retrain (nightly timer), score new cards, baselines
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

### Gmail + Calendar (KSE Google account)

- OAuth "Desktop app" client from a personal Cloud project (KSE blocks Cloud Console for students), the KSE account is a
  test user. Files next to `secrets.env`, both 0600: `google-client.json`, `google-token.json` (refresh token).
- Login only accepts a `@example.edu` account. Scopes: `gmail.readonly`, `calendar.events`. Nothing is sent or deleted in mail.
- Mail query (override `RADAR_GMAIL_QUERY`): KSE senders, last 3 days, without Moodle reminders, homework deadlines,
  grading notices and calendar invitations.
- Calendar event ids are stored in `opportunities.calendar_event_id` (comma-separated: timed event + deadline).

### Slack collector (plan B)

The workspace is at its 10/10 app limit, so it uses the browser session: token `xoxc-…` + cookie `d`.

- **Read-only by construction**: the client has an allowlist (`auth.test`, `conversations.list`,
  `conversations.history`, `users.info`); any other method is refused before the network.
  `conversations.history` does not change read state, so channels never get marked as read.
- Every run re-reads the last 14 days of the watched channels (default `channel-a`, `students`, `general`, `event`,
  `channel-b`, `channel-c`, `channel-d`; override with `RADAR_SLACK_CHANNELS=a,b`). No cursor state;
  the content hash finds new/edited messages. Slack runs are not snapshots, so nothing is marked gone.
- Unchanged messages reuse the stored body, so user names are resolved only for new messages.
- Dead session (`invalid_auth` etc.) → alert "log in again"; missing channel → alert; 0 messages in
  all channels → alert. One quiet channel is not an alert.
- 1.2 s between calls (history is Slack tier 3, ~50/min).

### MCP server (`radar mcp`)

A small dependency-free MCP server (stdio, JSON-RPC). The AI never writes SQL; it calls tools and code checks
everything it sends.

| Tool | What it does |
|---|---|
| `pending_items` | new/edited raw items; Notion rows that are `Closed` or past deadline are skipped by code first |
| `save_opportunity` | create/update a card; validates enums, lengths, `YYYY-MM-DD`, that the item did not change (`content_hash`), and that the **link is copied from the source** |
| `skip_item` | not an opportunity, with a reason |
| `find_opportunities` | search cards to merge duplicates (same thing in Slack and Notion) |
| `top_for_me` | best open cards: fit, then nearest deadline |
| `upcoming_deadlines` / `mark_reminded` | 7d / 2d reminders, never twice |
| `set_status` / `add_feedback` | statuses and feedback from chat (`skipped` needs a reason) |
| `mark_shown` / `radar_stats` | what went out in the digest; metrics |

The student's profile is **not** stored here: the AI reads current goals from the second-brain note
`main/start-here` on every run. The one hard rule lives in code: with `RADAR_ADULT_FROM=YYYY-MM-DD` (set in the MCP
config, outside git), a card with `min_age` 18+ whose deadline is before that date gets `fit_score` ≤ 20 and a
"missing: age" line.

### Metrics (`radar stats`)

North Star: **applications this month**. Around it, three questions:

- **Is it alive?** runs and ok runs per source, new items, last ok run.
- **Is it useful?** funnel: found → skipped by AI → cards → shown in digest → interested → applying → applied → accepted.
  Low conversion from shown to interested means fit scores are off.
- **Is the AI good?** normalizer backlog, MCP tool calls and errors (every call is logged in `tool_calls`), feedback
  (`fit_wrong`, `good_pick`, `missed`).

Nothing is cut by fit: the digest shows fit ≥ 50 in detail, 20–49 as one line each, and only counts the rest
("better to read one extra card than miss a chance"). A deadline in the past is rejected by code (use `skip_item`).

### Telegram replies (`radar tg sync`)

Replies are parsed by code, not AI: `#22 цікаво`, `#9 подав`, `#7 пропуск: причина` (reason required),
`#3 #23 пропуск: дубль`, `#30 any text` (feedback on a card), plain text (general feedback, read by the AI through
`recent_feedback`), `/top`, `/stats`. The bot answers every message with ✅/⚠️, so a lost message is visible.
Only `TG_CHAT_ID` is accepted (the bot is public). The update offset is stored in `kv`, saved after each update.
Telegram keeps updates for 24 h only: a laptop that is off longer loses replies (a VPS with a webhook fixes this).

Timer: `deploy/systemd/` in this repo; install or restore with `./deploy/systemd/install.sh`
(stop: `systemctl --user disable --now radar-tg-sync.timer`).

The digest never repeats cards: it shows only **fresh** ones (never shown, untouched), plus **in progress**
(interested/applying, every day until applied/skipped/expired) and deadline reminders. `#id пізніше` brings a card
back once.

New cards are also checked for duplicates by code (same normalized title or link); the AI must merge
(`opportunity_id`) or confirm `not_duplicate`.

### Secrets

`~/.config/opportunity-radar/secrets.env` (or `$RADAR_SECRETS`). The program refuses to read it if the
mode is wider than `0600`. `secrets.Secret` prints as `***` in `fmt`/JSON, errors name keys but never
values. Notion needs no secrets.

### Security

Source text is data only. The AI step has no tools besides the radar MCP, and code validates its JSON
(`CHECK` constraints in the schema are the last line of defense).
