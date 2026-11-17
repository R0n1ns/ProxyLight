"""Analyze completed experiments without pooling dependent request samples as repeats."""
from __future__ import annotations

import argparse
import array
import csv
import gzip
import hashlib
import json
import re
from datetime import datetime
from collections import defaultdict
from pathlib import Path

import numpy as np
import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt


def interval(values, seed=42):
    values = np.asarray(values, dtype=float)
    if len(values) < 2 or not np.isfinite(values).all():
        return None
    rng = np.random.default_rng(seed)
    draws = rng.choice(values, (10000, len(values)), replace=True).mean(axis=1)
    return {"estimate": float(values.mean()), "lower": float(np.percentile(draws, 2.5)),
            "upper": float(np.percentile(draws, 97.5)), "repeats": len(values)}


def acceptance(rows, expected_pairs=None):
    expected_pairs = {"h1": 5, "h2": 5} if expected_pairs is None else expected_pairs
    result = {}
    for protocol in ("h1", "h2"):
        expected = expected_pairs.get(protocol, 0)
        if expected == 0:
            result[protocol] = {"status": "not_measured", "reasons": ["protocol not planned"]}
            continue
        pairs = defaultdict(dict)
        duplicate = False
        for row in rows:
            s = row["scenario"]
            if s["Group"] == "core" and s["Protocol"] == protocol:
                duplicate |= s["Ratio"] in pairs[s["Pair"]]
                pairs[s["Pair"]][s["Ratio"]] = row
        reasons, overheads, differences, per_pair = [], [], [], []
        if not isinstance(expected, int) or expected < 2 or duplicate or set(pairs) != set(range(1, expected + 1)) or any(set(p) != {0, .1} for p in pairs.values()):
            result[protocol] = {"status": "inconclusive", "reasons": [f"{expected} complete unique independent pairs required"]}
            continue
        invalid = any(not r["valid"] for p in pairs.values() for r in p.values())
        for number, pair in sorted(pairs.items()):
            base, mirror = pair[0], pair[.1]
            if not all(np.isfinite(r.get(k, float("nan"))) for r in (base, mirror) for k in ("P99", "ErrorRate")) or base["P99"] <= 0:
                invalid = True
                continue
            overhead = (mirror["P99"] / base["P99"] - 1) * 100
            absolute = mirror["P99"] - base["P99"]
            overheads.append(overhead)
            differences.append(absolute)
            per_pair.append({"pair": number, "baseline_p99_ms": base["P99"], "mirror_p99_ms": mirror["P99"],
                             "overhead_percent": overhead, "delta_ms": absolute,
                             "valid": bool(base["valid"] and mirror["valid"])})
            if max(base["ErrorRate"], mirror["ErrorRate"]) > .001:
                reasons.append("primary error rate exceeds 0.1%")
            if mirror["ErrorRate"] - base["ErrorRate"] > .0005:
                reasons.append("primary error increase exceeds 0.05 percentage points")
            if mirror.get("MirrorDrop") is None or mirror["MirrorDrop"] >= .01:
                reasons.append("mirror drop is undefined or >=1%")
            if mirror.get("MirrorSuccess") is None or mirror["MirrorSuccess"] < .99:
                reasons.append("healthy shadow successful completion below 99%")
        ci = interval(overheads)
        status = "inconclusive"
        if invalid or ci is None:
            reasons.append("invalid generator/raw data or incomplete accounting")
        elif reasons or ci["lower"] >= 5:
            status = "fail"
        elif ci["upper"] < 5:
            status = "pass"
        else:
            reasons.append("95% interval crosses the 5% threshold")
        result[protocol] = {"status": status, "reasons": sorted(set(reasons)),
                            "overhead_percent": None if invalid else ci,
                            "delta_ms": None if invalid else interval(differences),
                            "valid_pairs": sum(p["valid"] for p in per_pair), "pairs": per_pair}
    return result


def verify_raw(directory, row):
    path = directory / row["scenario"]["ID"] / "measure" / "raw.json.gz"
    values = array.array("d")
    bins = defaultdict(lambda: {"latency": [], "errors": 0, "count": 0})
    try:
        with gzip.open(path, "rb") as stream:
            for line in stream:
                duration = b'"metric":"http_req_duration"' in line or b'"metric": "http_req_duration"' in line
                error_point = row["scenario"]["Group"] == "reload" and (b'"metric":"bench_errors"' in line or b'"metric": "bench_errors"' in line)
                if not duration and not error_point:
                    continue
                point = json.loads(line)
                if point.get("type") == "Point":
                    if duration:
                        values.append(point["data"]["value"])
                    if row["scenario"]["Group"] == "reload":
                        second = int(datetime.fromisoformat(point["data"]["time"].replace("Z", "+00:00")).timestamp())
                        if duration:
                            bins[second]["latency"].append(point["data"]["value"])
                        else:
                            bins[second]["errors"] += point["data"]["value"]
                            bins[second]["count"] += 1
        if not values:
            raise ValueError("no raw latency samples")
        quantiles = np.percentile(np.asarray(values), [50, 95, 99])
        row["raw_samples"] = len(values)
        row["raw_p99_ms"] = float(quantiles[2])
        if len(values) != round(row["Achieved"]*row["DurationSeconds"]):
            raise ValueError("raw sample count differs from completed request count")
        # A mismatch is diagnostic, never silently substituted into only one side of a pair.
        tolerance = max(.001, row["P99"] * .01)
        if abs(float(quantiles[2]) - row["P99"]) > tolerance:
            raise ValueError("raw p99 differs from k6 summary by more than 1%")
        if bins:
            with (directory / row["scenario"]["ID"] / "client-timeseries.csv").open("w", newline="") as f:
                writer = csv.writer(f)
                writer.writerow(["unix_second", "p99_ms", "error_rate", "samples"])
                for second, bucket in sorted(bins.items()):
                    if bucket["latency"]:
                        writer.writerow([second, np.percentile(bucket["latency"], 99), bucket["errors"]/max(1, bucket["count"]), len(bucket["latency"])])
    except (OSError, ValueError, EOFError, json.JSONDecodeError) as error:
        row["valid"] = False
        row["invalid_reasons"] = (row.get("invalid_reasons") or []) + [str(error)]


def save_figure(directory, name, fig):
    fig.tight_layout()
    fig.savefig(directory / (name + ".png"), dpi=180)
    fig.savefig(directory / (name + ".svg"))
    plt.close(fig)


def telemetry(directory, row):
    path = directory / row["scenario"]["ID"] / "telemetry.jsonl"
    if not path.exists():
        return []
    return [json.loads(line) for line in path.read_text().splitlines() if line.strip()]


def figures(directory, rows, decisions):
    charts = directory / "charts"
    charts.mkdir(exist_ok=True)
    loads = [r for r in rows if r["scenario"]["Group"] == "load" and r["valid"]]
    if loads:
        fig, ax = plt.subplots(figsize=(8, 5))
        for ratio in (0, .1):
            for key in ("P50", "P95", "P99"):
                points = defaultdict(list)
                for r in loads:
                    if r["scenario"]["Ratio"] == ratio:
                        points[r["scenario"]["RPS"]].append(r[key])
                x = sorted(points)
                ax.errorbar(x, [np.mean(points[v]) for v in x], yerr=[np.std(points[v], ddof=1) if len(points[v]) > 1 else 0 for v in x], marker="o", label=f"{key}, mirror {ratio:.0%}")
        ax.set(xlabel="Offered RPS", ylabel="Client HTTP duration (ms)", title="HTTP/1.1, 100 mixed routes; mean Р’В± run SD, up to 3 valid repeats")
        ax.legend(fontsize=8)
        save_figure(charts, "latency-rps", fig)
        fig, axes = plt.subplots(1, 2, figsize=(10, 4))
        for ratio in (0, .1):
            points = defaultdict(list)
            for r in loads:
                if r["scenario"]["Ratio"] == ratio:
                    cpu = (r["After"]["process_cpu_seconds_total"] - r["Before"]["process_cpu_seconds_total"]) / r["DurationSeconds"]
                    points[r["scenario"]["RPS"]].append((cpu, r["MaxRSS"] / 2**20))
            x = sorted(points)
            for i, axis in enumerate(axes):
                axis.plot(x, [np.mean([v[i] for v in points[n]]) for n in x], marker="o", label=f"mirror {ratio:.0%}")
        axes[0].set(xlabel="Offered RPS", ylabel="Mean process CPU cores")
        axes[1].set(xlabel="Offered RPS", ylabel="Peak sampled RSS (MiB)")
        for axis in axes:
            axis.legend()
        save_figure(charts, "resources-rps", fig)
    ratios = [r for r in rows if r["scenario"]["Group"] == "ratio" and r["valid"]]
    if ratios:
        groups = defaultdict(dict)
        for r in ratios:
            groups[r["scenario"]["Repeat"]][r["scenario"]["Ratio"]] = r
        points = defaultdict(list)
        for repeat in groups.values():
            if 0 in repeat and repeat[0]["P99"] > 0:
                for ratio, row in repeat.items():
                    points[ratio].append((row["P99"] / repeat[0]["P99"] - 1) * 100)
        fig, ax = plt.subplots(figsize=(7, 4))
        for ratio, values in sorted(points.items()):
            ci = interval(values)
            if ci:
                ax.errorbar(ratio * 100, ci["estimate"], yerr=[[ci["estimate"]-ci["lower"]], [ci["upper"]-ci["estimate"]]], fmt="o", color="C0")
        ax.axhline(5, color="red", linestyle="--", label="5% target")
        ax.set(xlabel="Mirror ratio (%)", ylabel="Paired p99 overhead (%)", title="HTTP/1.1; 95% run bootstrap, up to 3 valid repeats; exploratory")
        ax.legend()
        save_figure(charts, "overhead-ratio", fig)
    for group in ("fault", "reload", "soak"):
        selected = [r for r in rows if r["scenario"]["Group"] == group]
        if not selected:
            continue
        fig, axes = plt.subplots(2, 1, figsize=(9, 6), sharex=True)
        for row in selected:
            samples = [s for s in telemetry(directory, row) if "metrics" in s]
            if not samples:
                continue
            # Observer emits one sample per second; missing samples remain visible in raw timestamps.
            times = [datetime.fromisoformat(s["time"].replace("Z", "+00:00")).timestamp() for s in samples]
            x = [(v-times[0])/60 for v in times]
            label = row["scenario"]["Shadow"]
            if group == "soak":
                axes[0].plot(x, [s["metrics"].get("go_memstats_heap_alloc_bytes", 0)/2**20 for s in samples], label="heap allocated")
                axes[1].plot(x, [s["metrics"].get("go_goroutines", 0) for s in samples], label="goroutines")
            elif group == "reload":
                axes[0].plot(x, [s["metrics"].get("proxylight_config_reload_total.success", 0) for s in samples], label="successful reloads")
                axes[1].plot(x, [s["metrics"].get("proxylight_config_reload_total.error", 0) for s in samples], label="rejected reloads")
            else:
                axes[0].plot(x, [s["metrics"].get("proxylight_mirror_queue_depth", 0) for s in samples], label=label)
                axes[1].plot(x, [s["metrics"].get("mirror.dropped", 0)-row["Before"].get("mirror.dropped", 0) for s in samples], label=label)
        axes[0].set_ylabel("Heap (MiB)" if group == "soak" else "Reload count" if group == "reload" else "Queue depth")
        axes[1].set_ylabel("Goroutines" if group == "soak" else "Rejected count" if group == "reload" else "Cumulative mirror drops")
        axes[1].set_xlabel("Minutes since observer started")
        for axis in axes:
            axis.legend(fontsize=8)
        save_figure(charts, group, fig)
    fig, ax = plt.subplots(figsize=(7, 4))
    found = False
    for p, decision in decisions.items():
        pairs = [p for p in decision.get("pairs", []) if p["valid"]]
        if pairs:
            found = True
            ax.plot([r["pair"] for r in pairs], [r["overhead_percent"] for r in pairs], "o-", label=p)
    if found:
        ax.axhline(5, color="red", linestyle="--")
        ax.set(xlabel="Independent pair", ylabel="p99 overhead (%)", title="Valid 5-minute pairs only; invalid pairs omitted")
        ax.legend()
        save_figure(charts, "acceptance-pairs", fig)
    else:
        plt.close(fig)
    micro_file = directory / "microbenchmarks.txt"
    if micro_file.exists():
        pattern = r"BenchmarkRouterMixed/(indexed|linear)/(\d+)(?:-\d+)?\s+\d+\s+([\d.]+)\s+ns/op\s+(\d+)\s+B/op\s+(\d+)\s+allocs/op"
        points = defaultdict(list)
        for mode, n, ns, size, allocations in re.findall(pattern, micro_file.read_text()):
            points[(mode, int(n))].append((1e9/float(ns), float(size), float(allocations)))
        if points:
            fig, axes = plt.subplots(1, 3, figsize=(13, 4))
            for mode in ("indexed", "linear"):
                x = sorted(n for m, n in points if m == mode)
                for i, axis in enumerate(axes):
                    axis.errorbar(x, [np.mean([v[i] for v in points[(mode, n)]]) for n in x], yerr=[np.std([v[i] for v in points[(mode, n)]], ddof=1) if len(points[(mode,n)])>1 else 0 for n in x], marker="o", label=mode)
                    axis.set_xscale("log")
                    axis.set_xlabel("Mixed route count")
            for axis, label in zip(axes, ["Matches per second", "Bytes per match", "Allocations per match"]):
                axis.set_ylabel(label)
                axis.legend()
            fig.suptitle("Linux CPU 7; same-process microbenchmark repeats, mean +/- SD")
            save_figure(charts, "router-microbenchmarks", fig)
    for row in rows:
        if row["scenario"]["Group"] != "reload":
            continue
        path = directory / row["scenario"]["ID"] / "client-timeseries.csv"
        if path.exists():
            data = np.genfromtxt(path, delimiter=",", names=True)
            x = (data["unix_second"]-data["unix_second"][0])/60
            fig, axes = plt.subplots(2, 1, figsize=(9, 6), sharex=True)
            axes[0].plot(x, data["p99_ms"])
            axes[1].plot(x, data["error_rate"]*100)
            axes[0].set_ylabel("Client p99 per second (ms)")
            axes[1].set(xlabel="Minutes since first completed request", ylabel="Primary errors (%)")
            events = directory / row["scenario"]["ID"] / "reload-events.json"
            if events.exists():
                for event in json.loads(events.read_text()):
                    t = (datetime.fromisoformat(event["time"].replace("Z", "+00:00")).timestamp()-data["unix_second"][0])/60
                    for axis in axes:
                        axis.axvline(t, color="green" if event["kind"] == "valid" else "red", alpha=.3)
            axes[0].set_title("Reload events: green valid, red invalid; 1-second bins")
            save_figure(charts, "reload-client-latency-errors", fig)


def analyze(directory, raw=True):
    rows = []
    for path in sorted(directory.glob("*/result.json")):
        row = json.loads(path.read_text())
        if raw:
            verify_raw(directory, row)
        rows.append(row)
    manifest = json.loads((directory / "manifest.json").read_text())
    decisions = acceptance(rows, manifest.get("expected_pairs"))
    if not raw:
        for decision in decisions.values():
            if decision["status"] != "not_measured":
                decision["status"] = "inconclusive"
            decision.setdefault("reasons", []).append("raw validation skipped")
    status_path = directory / "run-status.json"
    run_status = json.loads(status_path.read_text()) if status_path.exists() else {"completed": False}
    cleanup_files = list(directory.glob("cleanup-*.json"))
    cleanup_ok = bool(cleanup_files) and all(json.loads(p.read_text())["passed"] for p in cleanup_files)
    result = {"completed": run_status.get("completed", False), "cleanup_passed": cleanup_ok, "raw_verified": raw, "cases": len(rows),
              "invalid_cases": [r["scenario"]["ID"] for r in rows if not r["valid"]], "acceptance": decisions,
              "method": "Mean paired relative p99 differences; percentile bootstrap over independent run pairs (10000 resamples, seed 42). Request samples are not treated as independent repeats."}
    manifest = json.loads((directory / "manifest.json").read_text())
    planned = {s["ID"] for s in manifest.get("planned_scenarios", [])}
    observed = {r["scenario"]["ID"] for r in rows}
    result["missing_planned_cases"] = sorted(planned - observed)
    result["measurement_quality"] = "valid" if raw and not result["invalid_cases"] and not result["missing_planned_cases"] else "inconclusive"
    if result["missing_planned_cases"] or (planned and not result["completed"]):
        for decision in decisions.values():
            if decision["status"] == "pass":
                decision["status"] = "inconclusive"
                decision.setdefault("reasons", []).append("planned suite incomplete")
    result["suite"] = manifest["suite"]
    result["incomplete_cases"] = [p.parent.name for p in directory.glob("*/config.json") if not (p.parent/"result.json").exists()]
    result["analysis_script_sha256"] = hashlib.sha256(Path(__file__).read_bytes()).hexdigest()
    result["functional_failures"] = [r["scenario"]["ID"] for r in rows if r["scenario"]["Group"] in ("fault", "reload", "soak") and (not r["valid"] or r["ErrorRate"] > .001)]
    (directory / "analysis.json").write_text(json.dumps(result, indent=2, allow_nan=False)+"\n")
    fields = ["scenario", "group", "protocol", "matcher", "routes", "offered_rps", "achieved_rps", "ratio", "body_bytes", "p50_ms", "p95_ms", "p99_ms", "primary_error_rate", "mirror_drop", "mirror_success", "selected", "generator_cpu_percent", "valid"]
    with (directory / "cases.csv").open("w", newline="") as stream:
        writer = csv.DictWriter(stream, fieldnames=fields)
        writer.writeheader()
        for r in rows:
            s = r["scenario"]
            writer.writerow(dict(zip(fields, [s["ID"], s["Group"], s["Protocol"], s["Matcher"], s["Routes"], s["RPS"], r["Achieved"], s["Ratio"], s["Body"], r["P50"], r["P95"], r["P99"], r["ErrorRate"], r.get("MirrorDrop"), r.get("MirrorSuccess"), r["After"].get("mirror.selected", 0)-r["Before"].get("mirror.selected", 0), r["MaxGeneratorCPU"], r["valid"]])))
    figures(directory, rows, decisions)
    lines = ["# Load experiment results", "", f"Completed cases: {len(rows)}. Suite {result['suite']} finished: {result['completed']}. Cleanup verified: {cleanup_ok}.", "", "| Protocol | Result | Mean p99 overhead | 95% interval |", "|---|---|---:|---:|"]
    for protocol, decision in decisions.items():
        ci = decision.get("overhead_percent")
        lines.append(f"| {protocol} | {decision['status']} | {ci['estimate']:.3f}% | [{ci['lower']:.3f}, {ci['upper']:.3f}]% |" if ci else f"| {protocol} | {decision['status']} | - | - |")
    for protocol, decision in decisions.items():
        for reason in decision.get("reasons", []):
            lines.append(f"\n{protocol}: {reason}.")
    lines += ["", "Results apply only to the recorded local Docker profile. These are client HTTP transfer durations; DNS, connection waiting and TLS setup are retained separately in raw k6 metrics. Warmup used a separate generator invocation, preserving proxy/backend runtime and pools. Profiling runs are excluded from acceptance.", "", result["method"], "", "See cases.csv, analysis.json and charts/*.png/*.svg. Invalid scenarios cannot prove a performance target."]
    (directory / "REPORT.md").write_text("\n".join(lines)+"\n", encoding="utf-8")
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("directory", type=Path)
    parser.add_argument("--skip-raw", action="store_true", help="quick exploratory analysis; does not validate raw latency")
    args = parser.parse_args()
    print(json.dumps(analyze(args.directory, not args.skip_raw), indent=2))
