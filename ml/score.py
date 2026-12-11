"""Score cards the current model has not scored yet (new or edited since).

Fast (~1 s): runs right before each digest (`radar digest send` calls it), so
cards created during the day get a score without retraining.

    uv run score.py
"""

from __future__ import annotations

import model as M  # first: sets thread env before numpy loads

import os
import sqlite3
from pathlib import Path

import joblib

from dataset import DEFAULT_DB
from train import card_frame, write_scores

NEEDS_SCORE = """
WHERE NOT EXISTS (SELECT 1 FROM ml_scores ms WHERE ms.opportunity_id = o.id
                  AND ms.model_version = ? AND ms.scored_at >= o.updated_at)
"""


def main() -> None:
    path = M.MODELS_DIR / "latest.joblib"
    if not path.exists():
        print("no model yet: run train.py")
        return
    bundle = joblib.load(path)
    db = Path(os.environ.get("RADAR_DB", DEFAULT_DB))
    with sqlite3.connect(db, timeout=10) as con:
        cards = card_frame(con, NEEDS_SCORE, (bundle["version"],))
        if cards.empty:
            print(f"model {bundle['version']}: nothing new to score")
            return
        p = bundle["model"].predict_proba(M.features(cards.assign(kind="card")))[:, 1]
        write_scores(con, cards["item_id"], p, bundle["version"])
    print(f"model {bundle['version']}: scored {len(cards)} cards")


if __name__ == "__main__":
    main()
