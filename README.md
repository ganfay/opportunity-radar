![opportunity-radar: finds student opportunities and learns which ones you want](docs/cover.png)

# opportunity-radar

A personal radar for student opportunities (internships, grants, jobs, events, practice) that **learns
what one student actually wants to see**. It reads the university's Slack, Notion site and mail, turns
posts into structured cards with an LLM, and a filter decides what goes into the Telegram digest: a plain
fit rule now, a small ML model once it measurably beats that rule. Every tap in the bot is a training
label, and the model retrains every night.

North Star metric: **real applications per month**, not "how many posts were found".

**Stack:** Go (collectors, SQLite, Telegram bot, MCP server) · Python + scikit-learn (model) · SQLite
(WAL) · Gemini through an MCP server (normalizer) · Google Gmail / Calendar APIs · systemd.

## Results so far

- ~650 posts collected from 3 sources in 2.5 weeks → 98 cards → **one application turned into a real win**
  (a scholarship card led to a successful financial-aid request).
- With 98 labels (92 cards), the old digest rule (Gemini fit ≥ 40, top 5) showed only **56%** of the
  cards the student wanted: it missed 11 of 25, including internships at Netflix and Waterloo.
- The model is **not better than a plain rule yet**, so the rule filters and the model only orders the
  digest. Measured on cards that neither the model nor its threshold saw (nested cross-validation):

| Policy (92 labeled cards, held-out) | Recall | Precision | Cards shown |
|---|---|---|---|
| Old digest: fit ≥ 40, top 5 | 0.56 | 0.61 | 23 |
| Rule: hide fit < 15 (**in use**) | **1.00** | 0.40 | 62 |
| Model, threshold for recall 1.0 | 1.00 | 0.27 | all |

The model switches itself on in the nightly run the day it keeps recall and beats the rule's precision.
Accuracy is shown but never optimized: with ~25% wanted cards, "hide everything" scores 75% accuracy
and misses everything.

**Less noise (16.12.2026).** Replaying 20 days of history (two digests a day) under the old and the new digest
rules: cards in plain sight 167 → 50, repeats of a card already seen 89 → 18, messages 34 → 28. Of the 103 labeled
cards the strong tier holds 24 wanted of 31, the fold 8 of 40, the hidden part 0 of 32. The tier rule was chosen on these
same labels, so expect somewhat worse on new cards. No model variant beat the plain fit score (95% interval
of the PR-AUC difference includes 0 for all six). Replay: `cmd/radar/replay_test.go`.

## How it works

```mermaid
flowchart LR
    S[Slack<br/>read-only session] --> C
    N[Notion site<br/>internal JSON API] --> C
    G[Gmail<br/>read-only] --> C
    C[collectors, Go<br/>no AI] --> R[(raw_items<br/>content hash diff)]
    R --> L[LLM normalizer<br/>via MCP, JSON checked by code]
    L --> O[(opportunities)]
    O --> M[model, Python<br/>P wanted]
    M --> D[Telegram digest<br/>+ 🎲 hidden cards]
    D --> T[taps: Так / Може / Ні / 👍 / 👎]
    T --> Lb[(labels)]
    Lb -->|nightly retrain| M
    T --> Cal[Google Calendar<br/>deadlines]
```

1. **Collectors** (Go, no AI) store posts in `raw_items`, one row per `source + external_id`, with a
   content hash. Only new or edited posts go further.
2. **Normalizer:** an LLM (Gemini in an agent IDE, hourly) reads pending posts through the radar's own
   MCP server and saves cards. It never writes SQL. Code validates every field: enums, dates, lengths,
   that the post has not changed since it was read, that the link is copied from the source (not
   invented), and duplicates.
3. **Model** (`ml/`, Python) scores each card: P(the student wants to see it).
4. **Digest** (Go) twice a day. Strong cards (fit ≥ 50, or a grant / internship / practice) come first in
   detail, the other cards the filter keeps are folded under "може бути", and nothing is repeated without a
   reason: an answered card comes back 3 days before its deadline or in the Monday review, a
   strong card without an answer gets a single last call 2 days before its deadline. A tap opens the card in one working message and puts its deadline
   into Google Calendar.

## The ML part

**Label.** "Did I want to see this?", which is not the same as "will I apply". A skip with "no time"
or "later" means the topic was right, so it counts as 1. Skips made by code (closed in the source, low
fit) are not labels. Labels come from:

- every status change in the bot (`Так`, `Може`, `Ні` + reason, `#id подав` …);
- `/label`: one card at a time, 👍 / 👎 / 🤷, plus a random sample of posts the LLM threw away. This
  measures what the LLM filter itself misses;
- 🎲 cards: in every digest 1–2 random cards the filter would hide are still shown with 👍 / 👎
  buttons. Without this, a hidden card is never seen and its label never exists, so recall could not
  be measured. The weekly review of the closest hidden calls is stored apart (`origin = review`),
  because it is not a random sample.

**Model.** Logistic regression over character n-gram TF-IDF of the card text (Ukrainian + English,
typos), the card type and the LLM's fit score as one feature. It is a simple model because there are
~100 labels, and its weights can be read.

**Threshold.** The lowest out-of-fold score a wanted *card* got, times 0.8. Raw posts are left out:
they are never scored in production, and one wanted raw post would pull the threshold to the floor.

**Facts.** Besides the card, the LLM extracts plain facts: is it paid, the lowest year of study, language,
effort (one-off / part-time / full-time), topic tags. They are one-hot / bag-of-tags features. Older
cards get them through the `cards_without_facts` / `set_facts` MCP tools.

**Evaluation.** A threshold picked on the same scores it is judged on gives recall 1.0 by construction,
so it proves nothing (an early version of this project reported exactly that). Recall and precision
come from nested cross-validation: each outer training part picks its own threshold from its inner
out-of-fold scores, and only the outer test cards are counted. PR-AUC (no threshold) is out-of-fold.
Each nightly run writes the metrics, the plain-rule baseline and the chosen mode to `ml_runs`; `/ml`
and a weekly chart show the model next to the rule. The model file is tied to its run: score.py loads
the version in `ml_runs` and checks its SHA-256 first (joblib files are pickles).

## Engineering notes

- **Slack is read-only by construction.** A personal-use client that reads channels the user is
  already in, with the user's own session. The client has an allowlist (`auth.test`, `conversations.list`,
  `conversations.history`, `users.info`) and refuses any other method before the network.
  `conversations.history` never marks channels as read.
- **Unofficial Notion API, loud failures.** The collector uses the JSON endpoints that the public page
  itself calls, instead of a headless browser (first run ≈ 10 s, then ≈ 3 s). Every watched part is
  counted: a layout change gives 0 items and an alert, not silence. Items are marked gone only after a
  healthy run.
- **Prompt injection.** Post text is data. The radar's MCP server gives the LLM only extraction tools
  (read posts, save / skip, facts) and read-only views; statuses, labels, reminders and digest state
  change only through the owner's taps in the bot (statuses also on the password-protected web board). Every tool input is validated by code, card links
  must appear in the source post, the LLM's free note is HTML-escaped (no links), and SQLite `CHECK`
  constraints are the last line of defense. The agent IDE that runs the LLM can expose other tools of
  its own; the daily prompt forbids them, but that is a prompt, not a sandbox: a local extractor
  (see next steps) removes this.
- **Privacy.** Post text, including Slack authors' names and the owner's mail, goes to a cloud LLM
  for extraction. The goals the LLM scores against are a small local file, not a personal notes
  vault.
- **Secrets.** One file outside git, refused if its mode is wider than `0600`. `Secret` prints as `***`
  in `fmt` and JSON, and errors name keys, never values. Google OAuth uses PKCE with a loopback
  redirect; mail scope is `gmail.readonly`.
- **One failing source never blocks the others.** Exit code `2` = alert, and alerts go into the digest.
- **Bot:** long polling with backoff. Only the owner's private chat and user id are accepted (the bot
  is public; group ids are refused at start), and the update offset is saved after every update, so a
  crash never applies a message twice. Long digests are split under Telegram's limit.
- Tests: Go (`go test ./...`): collectors with fake servers, validation, labels, model selection,
  secrets; Python scripts run on the real DB read-only.

## Setup

```bash
go build -o radar ./cmd/radar
./radar secrets init          # creates ~/.config/opportunity-radar/secrets.env (0600); fill it, see .env.example
./radar secrets check         # which keys are set (never prints values)
./radar google login          # optional: Gmail + Calendar (browser, once)
cd ml && uv sync && cd ..     # Python env for the model
./deploy/systemd/install.sh   # bot service + nightly retrain timer
```

All configuration (Slack workspace and channels, Notion site and pages, Google domain) lives in that
one private file. See [`.env.example`](.env.example). A real environment variable overrides the file.

## Commands

```bash
./radar collect all|notion|slack|gmail   # fetch, diff by hash, store
./radar images -days 60                   # once: pictures for Slack posts collected before (collect does it for new ones)
./radar runs | items -n 20 | top -n 10    # source health, newest posts, best open cards
./radar stats -days 30                    # funnel: found → cards → shown → interested → applied
./radar mcp                               # MCP server on stdio (for the LLM normalizer)
./radar tg serve                          # Telegram bot, always on (systemd)
./radar web passwd                        # print the password hash; put the line into secrets.env
./radar web                               # the board in a browser, http://127.0.0.1:8090
./radar web -trust-proxy                  # the same behind your own HTTPS proxy (login limit per visitor)
./radar digest send -note-file F          # score new cards, build and send the digest if the slot is due
./radar digest show                       # print the digest that would go out now (sends nothing)
./radar labels [backfill]                 # label counts / turn old statuses into labels
./radar ml train|score|eval               # retrain + metrics / score new cards / baselines
./radar tg mlchart                        # send the model chart now (also every Monday morning)
```

Bot: `/menu` (new cards, mine, deadlines; everything in one message that changes as you tap), `/label`, `/ml`, `/top`, `/stats`, and replies like `#22 цікаво`, `#7 пропуск: причина`,
`#29 нагадай 10.12`, `#9 подав`.

## Layout

```
cmd/radar/            CLI, Telegram bot, digest, MCP wiring
internal/collector/   notion, slack, gmail (no AI)
internal/opps/        cards, validation, statuses, reminders, labels, model-based selection
internal/store/       SQLite + migrations
internal/picture/     downloaded picture -> small clean JPEG
internal/web/         the board: server-side HTML, one password, no JS framework
internal/mcp/         small dependency-free MCP server (stdio JSON-RPC)
internal/google/      OAuth (PKCE), Calendar
ml/                   Python model: dataset, evaluate, train, score
deploy/systemd/       bot service, nightly retrain timer
```

## Status and next steps

- [x] Slack, Notion, Gmail collectors · LLM normalizer via MCP · Telegram bot with buttons · Calendar
- [x] Labels from every tap, `/label`, 🎲 exploration, nightly retrain, `/ml`; the model filters only once
  it beats the rule on held-out cards
- [x] The LLM extracts facts (paid, year of study, language, effort, tags) that feed the model; it no longer tunes
  scores to feedback. Its fit score stays as one feature because, with ~100 labels, text alone is weaker
- [x] Weekly chart of recall / precision in Telegram; weekly review of the closest hidden cards
- [ ] A local LLM extractor (Ollama) so the pipeline does not need the agent IDE
- [ ] Move to a VPS: webhook bot, cron collectors; open question: a free LLM extractor without the laptop
