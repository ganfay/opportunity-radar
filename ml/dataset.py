"""Training table for the radar model: one row per labeled item.

Reads the radar SQLite DB read-only (Go owns writes, except ml_scores / ml_runs).
A row is a card (opportunity) or a raw post the AI threw away. The label is the
newest answer for that item; "не знаю" (NULL) rows are dropped.

    uv run dataset.py            # class balance and a short summary
    uv run dataset.py --csv out  # also save the table
"""

from __future__ import annotations

import argparse
import os
import sqlite3
from pathlib import Path

import pandas as pd

DEFAULT_DB = Path.home() / ".local/share/opportunity-radar/radar.db"

# Newest label per item.
LATEST = """
WITH latest AS (
    SELECT l.* FROM labels l
    WHERE l.id = (SELECT MAX(id) FROM labels x
                  WHERE x.opportunity_id IS l.opportunity_id AND x.raw_item_id IS l.raw_item_id)
)
"""

CARDS = LATEST + """
SELECT 'card' AS kind, o.id AS item_id, l.label, l.origin, l.created_at AS labeled_at,
       o.title, COALESCE(o.org, '') AS org, o.type, COALESCE(o.format, '') AS format,
       COALESCE(o.summary, '') AS summary, COALESCE(o.requirements, '') AS requirements,
       o.deadline, o.created_at, COALESCE(o.min_age, 0) AS min_age,
       o.fit_ai, o.fit_score,
       COALESCE(o.paid, '') AS paid, COALESCE(o.min_year, 0) AS min_year, COALESCE(o.language, '') AS language,
       COALESCE(o.effort, '') AS effort, COALESCE(o.tags, '[]') AS tags,
       (SELECT group_concat(DISTINCT r.source) FROM opportunity_sources s JOIN raw_items r ON r.id = s.raw_item_id
        WHERE s.opportunity_id = o.id) AS sources,
       (SELECT group_concat(DISTINCT r.parent) FROM opportunity_sources s JOIN raw_items r ON r.id = s.raw_item_id
        WHERE s.opportunity_id = o.id) AS places,
       (SELECT group_concat(r.body, char(10)) FROM opportunity_sources s JOIN raw_items r ON r.id = s.raw_item_id
        WHERE s.opportunity_id = o.id) AS body
FROM latest l JOIN opportunities o ON o.id = l.opportunity_id
WHERE l.label IS NOT NULL
"""

RAWS = LATEST + """
SELECT 'raw' AS kind, r.id AS item_id, l.label, l.origin, l.created_at AS labeled_at,
       r.title, '' AS org, 'not_card' AS type, '' AS format,
       '' AS summary, '' AS requirements, NULL AS deadline, r.first_seen_at AS created_at, 0 AS min_age,
       NULL AS fit_ai, NULL AS fit_score,
       '' AS paid, 0 AS min_year, '' AS language, '' AS effort, '[]' AS tags,
       r.source AS sources, r.parent AS places, r.body
FROM latest l JOIN raw_items r ON r.id = l.raw_item_id
WHERE l.label IS NOT NULL
"""


def connect(db: Path) -> sqlite3.Connection:
    return sqlite3.connect(f"file:{db}?mode=ro", uri=True)


def load(db: Path | None = None) -> pd.DataFrame:
    """All labeled items, oldest first (for time-based splits)."""
    db = Path(os.environ.get("RADAR_DB", db or DEFAULT_DB))
    with connect(db) as con:
        df = pd.concat([pd.read_sql(CARDS, con), pd.read_sql(RAWS, con)], ignore_index=True)
    df["created_at"] = pd.to_datetime(df["created_at"], utc=True, format="ISO8601")
    df["labeled_at"] = pd.to_datetime(df["labeled_at"], utc=True, format="ISO8601")
    df["deadline"] = pd.to_datetime(df["deadline"], errors="coerce", utc=True)
    df["days_to_deadline"] = (df["deadline"] - df["created_at"]).dt.days
    df["text"] = (df["title"] + "\n" + df["org"] + "\n" + df["summary"] + "\n" + df["requirements"]
                  + "\n" + df["body"].fillna("")).str.strip()
    df["label"] = df["label"].astype(int)
    return df.sort_values("created_at").reset_index(drop=True)


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--db", type=Path, default=None)
    ap.add_argument("--csv", type=Path, help="save the table here")
    args = ap.parse_args()

    df = load(args.db)
    pos = int(df["label"].sum())
    print(f"labeled items: {len(df)}  (1: {pos}, 0: {len(df) - pos}, share of 1: {pos / max(len(df), 1):.0%})")
    print("\nby kind / type:")
    print(df.groupby(["kind", "type"])["label"].agg(n="size", positive="sum").to_string())
    print("\nby origin:")
    print(df.groupby("origin")["label"].agg(n="size", positive="sum").to_string())
    missed = df[(df["kind"] == "raw") & (df["label"] == 1)]
    if len(missed):
        print(f"\n⚠ AI filter threw away {len(missed)} posts you wanted:")
        for t in missed["title"]:
            print("  -", t[:90])
    if pos < 15 or len(df) - pos < 15:
        print("\nnot enough labels for a model yet: aim for >= 100 items with >= 15 of each class (/label in the bot)")
    if args.csv:
        df.drop(columns=["body"]).to_csv(args.csv, index=False)
        print(f"\nsaved {args.csv}")


if __name__ == "__main__":
    main()
