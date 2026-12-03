import json
import sys
from collections import defaultdict

marks = []
for line in open(sys.argv[1]):
    try:
        marks.append(json.loads(line))
    except ValueError:
        pass
targets = json.load(open(sys.argv[2]))
names = {}
for grp, rows in targets.items():
    for r in rows:
        names[r["id"]] = (r["handle"], grp, r["msgs"], r["depth"])


def sn(to):
    for k, v in names.items():
        if to.startswith(k[:8]) or k.startswith(to[:8]):
            return v
    return (to[:8], "base", 0, 0)


windows = []
open_ = {}
for m in marks:
    if m["m"] == "harness.start":
        open_[(m["label"], m["to"])] = m
    elif m["m"] == "harness.settled":
        s = open_.pop((m["label"], m["to"]), None)
        if s:
            windows.append((s["label"], s["to"], s["t"], m["t"]))


def ms(ns):
    return round(ns / 1e6, 1)


rows = []
for label, to, t0, t1 in windows:
    if ".back" in label:
        continue
    inside = [m for m in marks if t0 <= m.get("t", 0) <= t1]
    enter = [m for m in inside if m["m"] == "key"]
    hop = next((m for m in inside if m["m"] == "hop" and m.get("to", "").startswith(to[:8])), None)
    if not hop or not enter:
        continue
    start = [m for m in enter if m["t"] <= hop["t"]][-1]["t"]
    dial = next((m for m in inside if m["m"] == "hop.dial"), {})
    lineage = next((m for m in inside if m["m"] == "hop.lineage"), {})
    rd = next((m for m in inside if m["m"] == "hop.read" and m.get("kind") == "seed"), {})
    sp = defaultdict(float)
    cnt = defaultdict(int)
    mx = defaultdict(float)
    for m in inside:
        if m["m"].startswith("read.") and m.get("proc") == "angelus":
            sp[m["m"]] += m.get("ms", 0)
            cnt[m["m"]] += 1
            mx[m["m"]] = max(mx[m["m"]], m.get("ms", 0))
    heavy = [m for m in inside if m["m"] == "frame" and m["t"] >= start and (m.get("full") or m.get("bytes", 0) >= 1000)]
    first = next((m for m in inside if m["m"] == "frame" and m["t"] >= start and m.get("content")), None)
    rx = sum(m.get("bytes", 0) for m in inside if m["m"] == "wire.rx")
    h, g, nmsg, depth = sn(to)
    rows.append({
        "label": label, "aria": h, "group": g, "msgs": nmsg, "depth": depth,
        "hop_ms": hop.get("ms"),
        "dial_ms": dial.get("ms"),
        "lineage_ms": lineage.get("ms"),
        "seed_read_ms": rd.get("ms"),
        "parts": rd.get("parts"),
        "serverfor_ms": mx.get("read.serverfor"),
        "ir_read_ms": mx.get("read.restore.log"),
        "compose_ms": mx.get("read.restore.uiir"),
        "formdelta_ms": mx.get("read.restore.formdelta"),
        "study_ms": round(sp.get("read.study", 0), 1),
        "restore_ms": mx.get("read.restore.server"),
        "slice_ms": mx.get("read.slice"),
        "wire_kb": round(rx / 1024, 1),
        "client_after_read_ms": ms(hop["t"] - rd["t"]) if rd else None,
        "first_paint_ms": ms(first["t"] - start) if first else None,
        "settled_paint_ms": ms(heavy[-1]["t"] - start) if heavy else None,
    })

shell = [m for m in marks if m["m"] == "harness.shell"]
for m in shell:
    h, g, nmsg, depth = sn(m["to"])
    rows.append({"label": m["label"], "aria": h, "group": g, "msgs": nmsg, "depth": depth, "shell_wall_ms": m["wall_ms"]})

json.dump(rows, sys.stdout, indent=1)
print()
