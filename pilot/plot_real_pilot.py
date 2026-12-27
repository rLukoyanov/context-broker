#!/usr/bin/env python3
"""Plot real-agent pilot summary (CVT per seed + relative change) to PNG/SVG."""
import json
import sys
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib.ticker import FuncFormatter

BASELINE_COLOR = "#8c959f"
BROKER_COLOR = "#1a7f37"
BAD_COLOR = "#cf222e"
GRID = "#d8dee4"


def main() -> None:
    summary_path = Path(sys.argv[1]) if len(sys.argv) > 1 else Path("pilot/results/real-agent-summary.json")
    data = json.loads(summary_path.read_text(encoding="utf-8"))
    per_seed = data["per_seed"]
    agg = data["aggregate"]
    seeds = [str(r["seed"]) for r in per_seed]
    base_cvt = [r["cvt_baseline"] for r in per_seed]
    broker_cvt = [r["cvt_broker"] for r in per_seed]
    rel = [r["relative_change"] * 100.0 for r in per_seed]
    # Plot change relative to baseline: negative means the broker is cheaper.
    change = [-x for x in rel]
    mean_reduction = agg["mean_relative_change"] * 100.0
    mean_change = -mean_reduction
    model = ", ".join(data.get("models") or []) or "unknown"

    plt.rcParams.update(
        {
            "font.family": "DejaVu Sans",
            "font.size": 10,
            "axes.edgecolor": "#57606a",
            "axes.linewidth": 0.8,
            "axes.labelcolor": "#1c2430",
            "xtick.color": "#1c2430",
            "ytick.color": "#1c2430",
        }
    )
    fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(12.2, 4.8), gridspec_kw={"width_ratios": [1.35, 1.0]})
    fig.patch.set_facecolor("white")

    # Panel 1: grouped CVT bars.
    xs = list(range(len(seeds)))
    width = 0.36
    bars_b = ax1.bar([x - width / 2 for x in xs], base_cvt, width, label="without broker (baseline)", color=BASELINE_COLOR)
    bars_t = ax1.bar([x + width / 2 for x in xs], broker_cvt, width, label="with Context Broker", color=BROKER_COLOR)
    for bars, values, is_broker in ((bars_b, base_cvt, False), (bars_t, broker_cvt, True)):
        for index, (bar, value) in enumerate(zip(bars, values)):
            offset = 3.0
            if is_broker and abs(base_cvt[index] - broker_cvt[index]) < 0.006:
                offset = 14.0
            ax1.annotate(
                f"${value:.3f}",
                xy=(bar.get_x() + bar.get_width() / 2, bar.get_height()),
                xytext=(0, offset),
                textcoords="offset points",
                ha="center",
                va="bottom",
                fontsize=7.8,
                color="#1c2430",
            )
    ax1.set_xticks(xs)
    ax1.set_xticklabels([f"seed {s}" for s in seeds])
    ax1.set_ylabel("CVT, USD per verified task")
    ax1.set_title("CVT per verified task (lower is better)", loc="left", fontsize=12.5, fontweight="bold", pad=12)
    ax1.yaxis.set_major_formatter(FuncFormatter(lambda v, _: f"${v:.2f}"))
    ax1.set_ylim(0, max(max(base_cvt), max(broker_cvt)) * 1.28)
    ax1.grid(axis="y", color=GRID, linewidth=0.8)
    ax1.set_axisbelow(True)
    ax1.legend(frameon=False, loc="upper left", fontsize=9)
    for side in ("top", "right"):
        ax1.spines[side].set_visible(False)

    # Panel 2: signed CVT change per seed (negative = cheaper with broker).
    colors = [BROKER_COLOR if v <= 0 else BAD_COLOR for v in change]
    bars = ax2.bar(xs, change, width=0.58, color=colors)
    for bar, value in zip(bars, change):
        y = value + (-1.2 if value <= 0 else 1.2)
        ax2.annotate(
            f"{'−' if value <= 0 else '+'}{abs(value):.1f}%",
            xy=(bar.get_x() + bar.get_width() / 2, y),
            ha="center",
            va="top" if value <= 0 else "bottom",
            fontsize=9,
            fontweight="bold",
            color="#1c2430",
        )
    ax2.axhline(0, color="#57606a", linewidth=0.9)
    ax2.axhline(mean_change, color="#0969da", linestyle="--", linewidth=1.3, label=f"mean {mean_change:+.1f}%")
    ax2.set_xticks(xs)
    ax2.set_xticklabels([f"seed {s}" for s in seeds])
    ax2.set_ylabel("CVT change vs baseline, % (negative = cheaper)")
    ax2.set_title("CVT change with Context Broker", loc="left", fontsize=12.5, fontweight="bold", pad=12)
    ax2.yaxis.set_major_formatter(FuncFormatter(lambda v, _: f"{v:.0f}%"))
    low = min(0.0, min(change))
    high = max(0.0, max(change))
    span = max(high - low, 10.0)
    ax2.set_ylim(low - span * 0.30, high + span * 0.22)
    ax2.grid(axis="y", color=GRID, linewidth=0.8)
    ax2.set_axisbelow(True)
    ax2.legend(frameon=False, loc="lower right", fontsize=9)
    for side in ("top", "right"):
        ax2.spines[side].set_visible(False)

    ci = agg.get("relative_change_ci95")
    ci_text = f", 95% CI [{ci[0] * 100:.1f}%, {ci[1] * 100:.1f}%]" if ci else ""
    fig.suptitle(
        f"Real-agent pilot (Claude Code CLI, {model}) — {agg['runs']} runs × {data['methodology']['tasks_per_arm_per_run']} tasks/arm",
        x=0.055,
        ha="left",
        fontsize=14,
        fontweight="bold",
    )
    fig.text(
        0.055,
        0.015,
        f"Mean CVT change: {mean_change:+.1f}%{ci_text} (negative = cheaper); wins/losses {agg['wins']}/{agg['losses']}; "
        f"pass rate {agg['pass_rate_baseline'] * 100:.0f}% / {agg['pass_rate_broker'] * 100:.0f}%. "
        "Small-n pilot; harness calls broker via REST.",
        fontsize=8.5,
        color="#57606a",
    )
    fig.tight_layout(rect=[0.035, 0.06, 0.985, 0.90], w_pad=2.0)

    out_dir = summary_path.parent
    fig.savefig(out_dir / "real-agent-chart.png", dpi=160, facecolor="white")
    fig.savefig(out_dir / "real-agent-chart.svg", facecolor="white")
    plt.close(fig)


if __name__ == "__main__":
    main()
