#!/usr/bin/env python3
import json, subprocess, sys, time

sock, session, height, interval_ms, widths = sys.argv[1], sys.argv[2], int(sys.argv[3]), float(sys.argv[4]), sys.argv[5:]
start = time.monotonic()
stamps = []
for i, w in enumerate(widths):
    due = start + i * interval_ms / 1000.0
    delay = due - time.monotonic()
    if delay > 0:
        time.sleep(delay)
    stamps.append(time.monotonic())
    subprocess.run(["tmux", "-S", sock, "resize-window", "-t", session, "-x", w, "-y", str(height + 1)], check=False)
gaps = sorted((b - a) * 1000 for a, b in zip(stamps, stamps[1:]))
print(json.dumps({"events": len(stamps), "gap_ms_p50": gaps[len(gaps) // 2], "gap_ms_max": gaps[-1], "total_ms": (time.monotonic() - start) * 1000}))
