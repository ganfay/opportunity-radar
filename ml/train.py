"""Train the radar model on all labels, measure it honestly, score every card.

1. out-of-fold scores (the model never sees the item it scores) -> metrics and
   threshold; the same metrics for the baseline (Gemini fit as is);
2. fit on all labels, save the model, score all cards -> ml_scores;
3. one row in ml_runs (metrics JSON), shown by /ml in the bot.

    uv run train.py            # nightly (radar-ml.timer) or by hand
    uv run train.py --dry-run  # metrics only, writes nothing
"""

from __future__ import annotations

import model as M  # first: sets thread env before numpy loads

import argparse
import json
import sqlite3
from datetime import datetime, timezone
from pathlib import Path

import joblib
import pandas as pd

from dataset import DEFAULT_DB, load
import os

MIN_LABELS, MIN_EACH = 30, 8  # below this a model is noise: keep Gemini's fit

ALL_CARDS = """
SELECT 'card' AS kind, o.id AS item_id, o.title, COALESCE(o.org, '') AS org, o.type,
       COALESCE(o.summary, '') AS summary, COALESCE(o.requirements, '') AS requirements, o.fit_score,
       COALESCE(o.paid, '') AS paid, COALESCE(o.min_year, 0) AS min_year, COALESCE(o.language, '') AS language,
       COALESCE(o.effort, '') AS effort, COALESCE(o.tags, '[]') AS tags,
       (SELECT group_concat(r.body, char(10)) FROM opportunity_sources s JOIN raw_items r ON r.id = s.raw_item_id
        WHERE s.opportunity_id = o.id) AS body
FROM opportunities o
"""


def card_frame(con: sqlite3.Connection, where: str = "", args: tuple = ()) -> pd.DataFrame:
    df = pd.read_sql(ALL_CARDS + where, con, params=args)
    df["text"] = (df["title"] + "\n" + df["org"] + "\n" + df["summary"] + "\n" + df["requirements"]
                  + "\n" + df["body"].fillna("")).str.strip()
    return df


def write_scores(con: sqlite3.Connection, ids, p, version: str) -> None:
    now = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    con.executemany(
        """INSERT INTO ml_scores (opportunity_id, p, model_version, scored_at) VALUES (?, ?, ?, ?)
           ON CONFLICT (opportunity_id) DO UPDATE SET p = excluded.p, model_version = excluded.model_version,
           scored_at = excluded.scored_at""",
        [(int(i), float(x), version, now) for i, x in zip(ids, p)])


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--db", type=Path, default=None)
    ap.add_argument("--dry-run", action="store_true")
    args = ap.parse_args()
    db = Path(os.environ.get("RADAR_DB", args.db or DEFAULT_DB))

    df = load(db)
    y = df["label"].to_numpy()
    pos, neg = int(y.sum()), int(len(y) - y.sum())
    if len(y) < MIN_LABELS or pos < MIN_EACH or neg < MIN_EACH:
        print(f"not enough labels ({len(y)}: {pos} × 1, {neg} × 0); need {MIN_LABELS}+ with {MIN_EACH}+ of each")
        return

    oof = M.out_of_fold(df)
    thr = M.pick_threshold(y, oof)
    model_m = M.metrics(y, oof, thr)
    base_p = df["fit_score"].fillna(0).to_numpy(dtype=float) / 100
    base = {"hide_fit_lt_15": M.metrics(y, base_p, 0.15), "digest_fit_ge_40": M.metrics(y, base_p, 0.40)}

    version = datetime.now().strftime("%Y%m%d-%H%M")
    print(f"labels {len(y)} ({pos} × 1), threshold {thr:.3f}")
    for name, m in [("model (out-of-fold)", model_m)] + list(base.items()):
        print(f"  {name:22s} recall {m['recall']:.2f}  precision {m['precision'] or 0:.2f}  "
              f"accuracy {m['accuracy']:.2f}  PR-AUC {m['pr_auc']:.2f}  shown {m['shown']}/{m['n']}  missed {m['missed']}")
    if args.dry_run:
        return

    final = M.make_model().fit(M.features(df), y)
    M.MODELS_DIR.mkdir(parents=True, exist_ok=True)
    bundle = {"model": final, "threshold": thr, "version": version}
    joblib.dump(bundle, M.MODELS_DIR / f"model-{version}.joblib")
    joblib.dump(bundle, M.MODELS_DIR / "latest.joblib")

    with sqlite3.connect(db, timeout=10) as con:
        cards = card_frame(con)
        p = final.predict_proba(M.features(cards.assign(kind="card")))[:, 1]
        write_scores(con, cards["item_id"], p, version)
        con.execute("INSERT INTO ml_runs (model_version, n_labels, threshold, metrics, created_at) VALUES (?, ?, ?, ?, ?)",
                    (version, len(y), thr, json.dumps({"model": model_m, "baseline": base}),
                     datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")))
    print(f"model {version}: scored {len(cards)} cards, {int((p >= thr).sum())} above the threshold")


if __name__ == "__main__":
    main()
