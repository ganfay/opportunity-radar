"""How good is the radar at "show me what I want to see"? Baselines first.

A scorer gives every labeled item a score in [0, 1]; an item is SHOWN when
score >= threshold. Recall is the main metric (do not miss anything important);
accuracy is printed but never optimized (with ~25% positives, "hide everything"
already has 75% accuracy and misses everything).

    uv run evaluate.py
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
from pathlib import Path
from typing import Callable

import numpy as np
import pandas as pd
from sklearn.metrics import average_precision_score, brier_score_loss

from dataset import load

# The radar today: cards with fit < 15 are hidden at once, 20-49 are one line in the
# digest, >= 50 in detail. Raw posts the AI skipped never reach the owner (score 0).
AUTO_HIDE, DETAIL = 15, 50


@dataclass
class Result:
    name: str
    n: int
    positives: int
    shown: int
    recall: float
    precision: float
    accuracy: float
    pr_auc: float | None
    brier: float | None
    missed: list[str]


def score_metrics(name: str, y: np.ndarray, score: np.ndarray, threshold: float, titles: pd.Series,
                  probabilistic: bool = True) -> Result:
    shown = score >= threshold
    tp = int((shown & (y == 1)).sum())
    pos = int(y.sum())
    both = 0 < pos < len(y)
    return Result(
        name=name, n=len(y), positives=pos, shown=int(shown.sum()),
        recall=tp / pos if pos else float("nan"),
        precision=tp / shown.sum() if shown.sum() else float("nan"),
        accuracy=float((shown == (y == 1)).mean()),
        pr_auc=float(average_precision_score(y, score)) if both else None,
        brier=float(brier_score_loss(y, np.clip(score, 0, 1))) if (both and probabilistic) else None,
        missed=list(titles[(~shown) & (y == 1)]),
    )


def fit_score(df: pd.DataFrame) -> np.ndarray:
    """Current radar: fit_score (AI fit + code rules) / 100; AI-skipped posts = 0."""
    return (df["fit_score"].fillna(0).to_numpy(dtype=float)) / 100


def show_all(df: pd.DataFrame) -> np.ndarray:
    return np.ones(len(df))


def by_type(df: pd.DataFrame) -> np.ndarray:
    """A one-line rule: grants, internships and practice always; nothing else."""
    return df["type"].isin(["grant", "internship", "practice"]).to_numpy(dtype=float)


BASELINES: list[tuple[str, Callable[[pd.DataFrame], np.ndarray], float, bool]] = [
    ("show everything", show_all, 0.5, False),
    (f"radar now: hide fit < {AUTO_HIDE}", fit_score, AUTO_HIDE / 100, True),
    ("radar now: fit >= 20", fit_score, 0.20, True),
    ("digest until 11.12: fit >= 40", fit_score, 0.40, True),
    (f"radar now: fit >= {DETAIL} (detailed)", fit_score, DETAIL / 100, True),
    ("rule: grant/internship/practice", by_type, 0.5, False),
]


def report(results: list[Result]) -> None:
    rows = []
    for r in results:
        rows.append({
            "scorer": r.name, "shown": f"{r.shown}/{r.n}",
            "recall": f"{r.recall:.2f}", "precision": f"{r.precision:.2f}", "accuracy": f"{r.accuracy:.2f}",
            "PR-AUC": "-" if r.pr_auc is None else f"{r.pr_auc:.2f}",
            "Brier": "-" if r.brier is None else f"{r.brier:.3f}",
            "missed": len(r.missed),
        })
    print(pd.DataFrame(rows).to_string(index=False))


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--db", type=Path, default=None)
    args = ap.parse_args()

    df = load(args.db)
    y = df["label"].to_numpy()
    print(f"labeled items: {len(df)}, wanted (1): {int(y.sum())} = {y.mean():.0%}\n")
    results = [score_metrics(name, y, f(df), thr, df["title"], prob) for name, f, thr, prob in BASELINES]
    report(results)
    for r in results[1:4]:
        if r.missed:
            print(f"\n{r.name} — hid {len(r.missed)} you wanted:")
            for t in r.missed:
                print("  -", t[:90])
    print("\nrecall = of what you wanted, share shown (main). precision = of what was shown, share you wanted.")
    print("PR-AUC: ranking quality without a threshold (random = share of 1). Brier: lower = more honest probabilities.")


if __name__ == "__main__":
    main()
