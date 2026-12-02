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
    def col(k):
        return [r[k] for r in runs if r.get(k) is not None]
    events, settles, eps = col("events"), col("settles"), col("events_per_settle")
    gap50, gap95 = col("event_gap_ms_p50"), col("event_gap_ms_p95")
    first_f, last_f = col("last_event_to_first_frame_ms"), col("last_event_to_last_frame_ms")
    first_pair = [sum(r["toggle_cpu_ms"][0]) for r in runs if r["toggle_cpu_ms"]]
    later = [sum(p) / 1 for r in runs for p in r["toggle_cpu_ms"][1:]]
    return {
        "runs": len(runs),
        "storm_cpu_ms_p50": statistics.median(storm) if storm else None,
        "storm_cpu_ms_p95": pct(storm, 0.95),
        "settle_ms_p50": statistics.median(settle) if settle else None,
        "settle_ms_p95": pct(settle, 0.95),
        "frames_in_storm_p50": statistics.median(frames) if frames else None,
        "resize_events_p50": statistics.median(events) if events else None,
        "settles_per_storm_p50": statistics.median(settles) if settles else None,
        "events_per_settle_p50": statistics.median(eps) if eps else None,
        "event_gap_ms_p50": statistics.median(gap50) if gap50 else None,
        "event_gap_ms_p95_over_runs": statistics.median(gap95) if gap95 else None,
        "last_event_to_first_frame_ms_p50": statistics.median(first_f) if first_f else None,
        "last_event_to_first_frame_ms_p95": pct(first_f, 0.95),
        "last_event_to_last_frame_ms_p50": statistics.median(last_f) if last_f else None,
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
