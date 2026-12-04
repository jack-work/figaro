#!/usr/bin/env python3
import json, sys


def pct(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, round(q * (len(xs) - 1)))] if xs else None


events, settles, frames = [], [], []
for line in open(sys.argv[1]):
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if m.get("m") == "resize.event":
        events.append(m["t"])
    elif m.get("m") == "resize.settle":
        settles.append(m)
    elif m.get("m") == "frame":
        frames.append(m["t"])
gaps = [(b - a) / 1e6 for a, b in zip(events, events[1:])]
print(f"resize events        {len(events)}")
print(f"event gap ms         p50 {pct(gaps, .5)}  p95 {pct(gaps, .95)}  max {max(gaps) if gaps else None}")
print(f"settles              {len(settles)}")
if settles:
    print(f"events per settle    mean {len(events) / len(settles):.1f}  max {max(s['events'] for s in settles)}")
    print(f"burst ms             p50 {pct([s['ms'] for s in settles], .5)}  max {max(s['ms'] for s in settles)}")
delays = []
for s in settles:
    after = [t for t in frames if t >= s["t"]]
    if after:
        delays.append((min(after) - s["t"]) / 1e6)
print(f"settle to first frame ms   p50 {pct(delays, .5)}  p95 {pct(delays, .95)}")
if events and settles:
    last = max(events)
    after = [t for t in frames if t > last]
    print(f"last event to first frame ms   {(min(after) - last) / 1e6 if after else None}")
