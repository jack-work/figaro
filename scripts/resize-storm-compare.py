#!/usr/bin/env python3
import glob, json, statistics, sys


def load(out, unit):
    runs = []
    for f in sorted(glob.glob(f"{out}/{unit}-run-[0-9]*.json")):
        runs.append(json.load(open(f)))
    return runs


def pct(xs, q):
    xs = sorted(xs)
    if not xs:
        return None
    i = min(len(xs) - 1, round(q * (len(xs) - 1)))
    return xs[i]


def summarize(runs):
    storm = [r["storm_cpu_ms"] for r in runs]
    settle = [r["settle_ms"] for r in runs if r["settle_ms"] is not None]
    frames = [r["frames_in_storm"] for r in runs]
    rss = [r["peak_rss_kb"] for r in runs]
    first_pair = [sum(r["toggle_cpu_ms"][0]) for r in runs if r["toggle_cpu_ms"]]
    later = [sum(p) / 1 for r in runs for p in r["toggle_cpu_ms"][1:]]
    return {
        "runs": len(runs),
        "storm_cpu_ms_p50": statistics.median(storm) if storm else None,
        "storm_cpu_ms_p95": pct(storm, 0.95),
        "settle_ms_p50": statistics.median(settle) if settle else None,
        "settle_ms_p95": pct(settle, 0.95),
        "frames_in_storm_p50": statistics.median(frames) if frames else None,
        "peak_rss_mb_p50": statistics.median(rss) / 1024 if rss else None,
        "toggle_first_roundtrip_cpu_ms_p50": statistics.median(first_pair) if first_pair else None,
        "toggle_later_roundtrip_cpu_ms_p50": statistics.median(later) if later else None,
    }


out, base, head = sys.argv[1:4]
b, h = summarize(load(out, base)), summarize(load(out, head))
print(f"{'metric':44} {'base':>12} {'head':>12} {'ratio':>8}")
for k in b:
    x, y = b[k], h[k]
    ratio = f"{x / y:.2f}x" if isinstance(x, (int, float)) and isinstance(y, (int, float)) and y else ""
    fx = f"{x:.1f}" if isinstance(x, float) else str(x)
    fy = f"{y:.1f}" if isinstance(y, float) else str(y)
    print(f"{k:44} {fx:>12} {fy:>12} {ratio:>8}")
