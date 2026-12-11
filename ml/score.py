"""Score cards the current model has not scored yet (new or edited since).

Fast (~1 s): runs right before each digest (`radar digest send` calls it), so
cards created during the day get a score without retraining.

    uv run score.py
"""

from __future__ import annotations

import model as M  # first: sets thread env before numpy loads

import hashlib
import json
import os
import sqlite3
from pathlib import Path

import joblib

from dataset import DEFAULT_DB
from train import card_frame, stamp, write_scores

NEEDS_SCORE = """
WHERE NOT EXISTS (SELECT 1 FROM ml_scores ms WHERE ms.opportunity_id = o.id
                  AND ms.model_version = ? AND ms.scored_at > o.updated_at)
"""


def current(con: sqlite3.Connection) -> tuple[str, str] | None:
    """(version, sha256) of the model in use: the newest ml_runs row, so the file and
    the threshold Go reads always belong together."""
    row = con.execute("SELECT model_version, metrics FROM ml_runs ORDER BY id DESC LIMIT 1").fetchone()
    if row is None:
        return None
    return row[0], json.loads(row[1]).get("sha256", "")


def main() -> None:
    db = Path(os.environ.get("RADAR_DB", DEFAULT_DB))
    with sqlite3.connect(db, timeout=30) as con:
        cur = current(con)
        if cur is None:
            print("no model yet: run train.py")
            return
        version, sha = cur
        path = M.MODELS_DIR / f"model-{version}.joblib"
        data = path.read_bytes() if path.exists() else b""
        if not sha or hashlib.sha256(data).hexdigest() != sha:
            raise SystemExit(f"model {version}: file missing or not the one train.py wrote; run train.py")
        bundle = joblib.load(path)
        now = stamp()
        cards = card_frame(con, NEEDS_SCORE, (version,))
        if cards.empty:
            print(f"model {version}: nothing new to score")
            return
        p = bundle["model"].predict_proba(M.features(cards.assign(kind="card")))[:, 1]
        write_scores(con, cards["item_id"], p, version, now)
    print(f"model {version}: scored {len(cards)} cards")


if __name__ == "__main__":
    main()
