"""The radar model: P(the owner wants to see this card).

Features: the card text (character n-grams: Ukrainian + English, typos), the card
type, card vs raw post, and Gemini's fit score as one feature among others.
LogisticRegression: little data, so a simple model whose weights can be read.
"""

from __future__ import annotations

import os

# sklearn/BLAS hang on many cores with tiny data: one thread is fast here.
os.environ.setdefault("OMP_NUM_THREADS", "1")
os.environ.setdefault("OPENBLAS_NUM_THREADS", "1")

import json  # noqa: E402
from pathlib import Path  # noqa: E402

import numpy as np  # noqa: E402
import pandas as pd  # noqa: E402
from sklearn.compose import ColumnTransformer  # noqa: E402
from sklearn.feature_extraction.text import CountVectorizer, TfidfVectorizer  # noqa: E402
from sklearn.linear_model import LogisticRegression  # noqa: E402
from sklearn.metrics import average_precision_score, brier_score_loss  # noqa: E402
from sklearn.model_selection import RepeatedStratifiedKFold  # noqa: E402
from sklearn.pipeline import Pipeline  # noqa: E402
from sklearn.preprocessing import OneHotEncoder  # noqa: E402

MODELS_DIR = Path(os.environ.get("RADAR_MODELS", Path.home() / ".local/share/opportunity-radar/models"))

# Threshold: the lowest out-of-fold score of a wanted item, times this margin
# (recall-first: better one extra card than a missed one), kept inside the bounds.
THRESHOLD_MARGIN = 0.8
THRESHOLD_MIN, THRESHOLD_MAX = 0.02, 0.5


FACTS = ["paid", "min_year", "language", "effort"]  # extracted by the LLM; "" / 0 = the post does not say


def _col(df: pd.DataFrame, name: str, default):
    return df[name] if name in df else pd.Series([default] * len(df), index=df.index)


def features(df: pd.DataFrame) -> pd.DataFrame:
    out = pd.DataFrame({
        "text": df["text"].fillna(""),
        "type": df["type"].fillna("other"),
        "kind": df["kind"].fillna("card"),
        "fit": df["fit_score"].fillna(0).astype(float) / 100,
    })
    for f in FACTS:
        out[f] = _col(df, f, "").fillna("").astype(str).replace({"0": "", "": "unknown"})
    # tags JSON array -> "go ai finance" for a bag-of-tags
    # (a constant token keeps the vocabulary non-empty while old cards have no tags)
    out["tags"] = "_" + _col(df, "tags", "[]").fillna("[]").map(
        lambda s: "".join(" " + t.replace(" ", "_") for t in json.loads(s or "[]")) if s else "")
    return out


def make_model() -> Pipeline:
    cols = ColumnTransformer([
        ("text", TfidfVectorizer(analyzer="char_wb", ngram_range=(3, 5), min_df=2, sublinear_tf=True,
                                 max_features=20000), "text"),
        ("cat", OneHotEncoder(handle_unknown="ignore"), ["type", "kind"] + FACTS),
        ("tags", CountVectorizer(binary=True, token_pattern=r"[^ ]+", min_df=1), "tags"),
        ("fit", "passthrough", ["fit"]),
    ])
    return Pipeline([("features", cols),
                     ("clf", LogisticRegression(alpha=1 / 3, class_weight="balanced", max_iter=2000))])


def out_of_fold(df: pd.DataFrame, repeats: int = 4, seed: int = 0) -> np.ndarray:
    """Each item scored by models that never saw it (5-fold, repeated, averaged)."""
    X, y = features(df), df["label"].to_numpy()
    total, count = np.zeros(len(y)), np.zeros(len(y))
    for train, test in RepeatedStratifiedKFold(n_splits=5, n_repeats=repeats, random_state=seed).split(X, y):
        m = make_model().fit(X.iloc[train], y[train])
        total[test] += m.predict_proba(X.iloc[test])[:, 1]
        count[test] += 1
    return total / count


def pick_threshold(y: np.ndarray, p: np.ndarray, card: np.ndarray | None = None) -> float:
    """Below the lowest-scored wanted CARD, with a margin.

    Only cards count: raw posts are never scored in production, and their scores are
    low by construction (no fit, no type), so one wanted raw post would pull the
    threshold to the floor and switch the filter off.
    """
    if card is None:
        card = np.ones(len(y), dtype=bool)
    wanted = p[(y == 1) & card]
    if len(wanted) == 0:
        return THRESHOLD_MIN
    thr = float(wanted.min()) * THRESHOLD_MARGIN
    return float(min(max(thr, THRESHOLD_MIN), THRESHOLD_MAX))


def shown_metrics(y: np.ndarray, shown: np.ndarray, p: np.ndarray | None = None) -> dict:
    tp = int((shown & (y == 1)).sum())
    pos = int(y.sum())
    both = p is not None and 0 < pos < len(y)
    return {
        "n": int(len(y)), "positives": pos, "shown": int(shown.sum()),
        "recall": tp / pos if pos else None,
        "precision": tp / int(shown.sum()) if shown.sum() else None,
        "accuracy": float((shown == (y == 1)).mean()) if len(y) else None,
        "pr_auc": float(average_precision_score(y, p)) if both else None,
        "brier": float(brier_score_loss(y, np.clip(p, 0, 1))) if both else None,
        "missed": int(((~shown) & (y == 1)).sum()),
    }


def metrics(y: np.ndarray, p: np.ndarray, threshold: float) -> dict:
    return shown_metrics(y, p >= threshold, p)


def nested_eval(df: pd.DataFrame, repeats: int = 2, seed: int = 0) -> dict:
    """Honest threshold metrics, on cards only.

    Recall measured with the same scores the threshold was picked on is 1.0 by
    construction. Here each outer training part picks its own threshold (from its
    inner out-of-fold scores), and the outer test cards, never seen by either the
    model or the threshold, are judged with it. Counts are pooled over all folds.
    """
    X, y = features(df), df["label"].to_numpy()
    card = (df["kind"] == "card").to_numpy()
    ys, shown, thrs = [], [], []
    for train, test in RepeatedStratifiedKFold(n_splits=5, n_repeats=repeats, random_state=seed).split(X, y):
        inner = out_of_fold(df.iloc[train].reset_index(drop=True), repeats=1, seed=seed)
        thr = pick_threshold(y[train], inner, card[train])
        p = make_model().fit(X.iloc[train], y[train]).predict_proba(X.iloc[test])[:, 1]
        keep = card[test]
        ys.append(y[test][keep])
        shown.append(p[keep] >= thr)
        thrs.append(thr)
    out = shown_metrics(np.concatenate(ys), np.concatenate(shown))
    out["repeats"] = repeats
    out["threshold_range"] = [float(min(thrs)), float(max(thrs))]
    return out
