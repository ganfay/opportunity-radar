"""Weekly chart: is the model getting better? (PNG for Telegram)

Top: recall and precision of each day's last training run (held-out labels).
Bottom: how many labels the model learned from. Two panels, not two y-axes.

    uv run report.py --out /tmp/radar-ml.png
"""

from __future__ import annotations

import argparse
import json
import os
import sqlite3
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
import pandas as pd  # noqa: E402

from dataset import DEFAULT_DB  # noqa: E402

# Reference palette (dataviz skill), light mode, validated: slot 1 blue, slot 2 orange.
BLUE, ORANGE = "#257de0", "#f47230"
SURFACE, TEXT, TEXT2, GRID = "#ffffff", "#191919", "#666666", "#e6e6e6"


def runs(db: Path) -> pd.DataFrame:
    with sqlite3.connect(f"file:{db}?mode=ro", uri=True) as con:
        df = pd.read_sql("SELECT n_labels, metrics, created_at FROM ml_runs ORDER BY id", con)
    if df.empty:
        return df
    js = df["metrics"].map(json.loads)
    df["recall"] = js.map(lambda x: x["model"].get("recall"))
    df["precision"] = js.map(lambda x: x["model"].get("precision"))
    df["rule_precision"] = js.map(lambda x: x.get("baseline", {}).get("hide_fit_lt_15", {}).get("precision"))
    df["day"] = pd.to_datetime(df["created_at"], utc=True).dt.tz_convert("Europe/Kyiv").dt.date
    # one point per day: its last run, as a whole row (not the last non-null per column)
    return df.drop_duplicates("day", keep="last").reset_index(drop=True)


def style(ax) -> None:
    ax.set_facecolor(SURFACE)
    for side in ("top", "right", "left"):
        ax.spines[side].set_visible(False)
    ax.spines["bottom"].set_color(GRID)
    ax.tick_params(colors=TEXT2, labelsize=9, length=0)
    ax.grid(axis="y", color=GRID, linewidth=0.8)
    ax.set_axisbelow(True)


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", type=Path, required=True)
    ap.add_argument("--db", type=Path, default=None)
    args = ap.parse_args()
    db = Path(os.environ.get("RADAR_DB", args.db or DEFAULT_DB))
    df = runs(db)
    if df.empty:
        print("no training runs yet")
        return

    x = list(range(len(df)))
    labels = [d.strftime("%d.%m") for d in df["day"]]
    fig, (top, bottom) = plt.subplots(2, 1, figsize=(8, 5.6), height_ratios=[3, 1.3], dpi=150,
                                      facecolor=SURFACE, sharex=True)
    fig.subplots_adjust(left=0.08, right=0.84, top=0.82, bottom=0.08, hspace=0.25)
    fig.text(0.08, 0.955, "Чи вчиться модель радара", fontsize=14, color=TEXT, weight="bold")
    fig.text(0.08, 0.905, "Перевірка на картках, яких ні модель, ні поріг не бачили · одна точка = останнє навчання дня\n"
             "recall — з того, що ти хотів, скільки показано · precision — з показаного, скільки тобі цікаве",
             fontsize=9, color=TEXT2, va="top", linespacing=1.5)

    style(top)
    for col, color, name in (("recall", BLUE, "recall"), ("precision", ORANGE, "precision")):
        y = df[col].astype(float)
        top.plot(x, y, color=color, linewidth=2, marker="o", markersize=6,
                 markeredgecolor=SURFACE, markeredgewidth=1.5, solid_capstyle="round")
        # direct label at the line end: name + latest value (no legend needed)
        top.annotate(f"{name} {y.iloc[-1]:.2f}", (x[-1], y.iloc[-1]), xytext=(10, 0), textcoords="offset points",
                     va="center", fontsize=10, color=TEXT)
    rule = df["rule_precision"].astype(float)
    if rule.notna().any():  # the bar the model must beat
        top.plot(x, rule, color=TEXT2, linewidth=1.2, linestyle="--")
        top.annotate(f"правило fit<15 {rule.iloc[-1]:.2f}", (x[-1], rule.iloc[-1]), xytext=(10, -12),
                     textcoords="offset points", va="center", fontsize=8.5, color=TEXT2)
    top.set_ylim(0, 1.05)
    top.set_yticks([0, 0.25, 0.5, 0.75, 1])

    style(bottom)
    bottom.bar(x, df["n_labels"], width=0.35, color=BLUE)
    bottom.annotate(f"{int(df['n_labels'].iloc[-1])} міток", (x[-1], df["n_labels"].iloc[-1]), xytext=(0, 4),
                    textcoords="offset points", ha="center", va="bottom", fontsize=10, color=TEXT)
    bottom.set_ylim(0, max(df["n_labels"]) * 1.35)
    bottom.set_title("скільки міток", fontsize=8.5, color=TEXT2, loc="left", pad=4)
    bottom.set_xticks(x, labels)
    if len(x) == 1:
        bottom.set_xlim(-1, 1)

    args.out.parent.mkdir(parents=True, exist_ok=True)
    fig.savefig(args.out, facecolor=SURFACE)
    print(f"saved {args.out}")


if __name__ == "__main__":
    main()
