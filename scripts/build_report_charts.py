import json
from pathlib import Path
import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt
root = Path.cwd()
current = root / "bench/results/20261117T160449Z"
charts = root / "delivery/report/charts"
charts.mkdir(parents=True, exist_ok=True)
def read(p): return json.loads(p.read_text(encoding="utf-8-sig"))
previous = [(name, read(root / "bench/results" / name / "analysis.json")) for name in ("20261116T132530Z", "20261117T071402Z")]
cases = [read(p) for p in sorted(current.glob("*/result.json"))]
fig, ax = plt.subplots(figsize=(8, 3.2))
for index, (name, data) in enumerate(previous):
    for proto, decision in data["acceptance"].items():
        ci = decision.get("overhead_percent")
        if ci:
            y = index * 2 + (proto == "h2")
            ax.errorbar(ci["estimate"], y, xerr=[[ci["estimate"]-ci["lower"]], [ci["upper"]-ci["estimate"]]], fmt="o", capsize=5)
            ax.text(ci["upper"]+.2, y, f"n={ci['repeats']}", va="center", fontsize=9)
ax.set_yticks([1, 2, 3], ["16 Nov H2", "17 Nov H1", "17 Nov H2"])
ax.axvline(5, color="red", linestyle="--", label="5% threshold")
ax.set(xlabel="Paired p99 overhead (%), 95% bootstrap interval", ylim=(3.7, .3))
ax.set_xlim(-7.5,12)
ax.grid(axis="x", alpha=.2)
ax.legend(fontsize=9)
fig.tight_layout(); fig.savefig(charts / "previous-intervals.png", dpi=180); plt.close(fig)
fig, axes = plt.subplots(1, 2, figsize=(8, 3))
calibration = sorted([r for r in cases if r["scenario"]["Group"] == "calibration"], key=lambda r:r["scenario"]["RPS"])
for valid, color, label in [(True,"#136f63","Valid measurement"),(False,"#bc4749","Invalid measurement")]:
    rows = [r for r in calibration if r["valid"] == valid]
    axes[0].scatter([r["scenario"]["RPS"] for r in rows], [r["P99"] for r in rows], color=color, label=label)
    axes[1].scatter([r["scenario"]["RPS"] for r in rows], [r["MaxGeneratorCPU"] for r in rows], color=color)
axes[0].axhline(50,color="gray",linestyle="--"); axes[0].set_ylabel("Client p99 (ms)")
axes[1].axhline(240,color="gray",linestyle="--"); axes[1].set_ylabel("Generator peak CPU (%)")
for ax in axes: ax.set_xlabel("Offered load (requests/s)"); ax.grid(alpha=.2)
axes[0].legend(fontsize=8)
fig.tight_layout(); fig.savefig(charts / "final-calibration.png",dpi=180); plt.close(fig)

