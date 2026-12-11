# ml/ — the model that learns what the owner wants to see

Python (uv). Go writes `labels`; Python reads the DB read-only and (from phase 3) writes `ml_scores` / `ml_runs`.
Plan and phases: `../docs/ML_PLAN.md`.

```bash
cd ml
uv run dataset.py          # labeled items, class balance, what the AI filter threw away
uv run dataset.py --csv /tmp/x.csv
```

Labels come from: history (`radar labels backfill`), statuses and buttons in the bot (automatic), and `/label` in the bot
(one card at a time, 👍 / 👎 / 🤷, plus 30 random posts the AI skipped). DB path: `RADAR_DB` or the default
`~/.local/share/opportunity-radar/radar.db`.
