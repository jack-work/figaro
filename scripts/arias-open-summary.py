import glob
import json
import os
import sys

out, unit = sys.argv[1:3]


def pct(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, round(q * (len(xs) - 1)))] if xs else None


summary = {}
for tag in ("cold", "cached"):
    runs = [json.load(open(f)) for f in sorted(glob.glob(f"{out}/{unit}-pager-{tag}-*.json"))]
    runs = [r for r in runs if "error" not in r]
    first = [r["first_frame_ms"] for r in runs if r.get("first_frame_ms") is not None]
    last = [r["last_frame_ms"] for r in runs if r.get("last_frame_ms") is not None]
    loads = [l for r in runs for l in r["loads"] if l.get("m") == "form.load"]
    paints = [l["ms"] for r in runs for l in r["loads"] if l.get("m") == "key.paint" and l.get("view") == "pit"]
    lists = []
    for f in sorted(glob.glob(f"{out}/{unit}-pager-{tag}-*.list")):
        v = open(f).read().split()[1]
        if v != "none":
            lists.append(int(v) / 1000)
    summary[tag] = {
        "runs": len(runs),
        "key_to_list_on_screen_ms_p50": pct(lists, 0.5),
        "key_to_list_on_screen_ms_p95": pct(lists, 0.95),
        "pit_paint_ms_p50": pct(paints, 0.5),
        "first_frame_ms_p50": pct(first, 0.5),
        "first_frame_ms_p95": pct(first, 0.95),
        "last_frame_ms_p50": pct(last, 0.5),
        "last_frame_ms_p95": pct(last, 0.95),
        "key_to_list_on_screen_ms_max": max(lists) if lists else None,
        "wire_rx_bytes_p50": pct([r["wire_rx_bytes"] for r in runs], 0.5),
        "load_avg": [r.get("load_before") for r in runs],
        "form_loads": [{k: l.get(k) for k in ("from", "delta", "ms", "since", "version", "patches", "bytes")} for l in loads][:4],
    }

seq, par = [], []
for line in open(f"{out}/{unit}-distinct.txt"):
    f = line.split()
    if f[0] == "seq":
        seq.append(int(f[2]) / 1000)
    elif f[0] == "par-total-us":
        par.append(int(f[1]) / 1000)
summary["distinct_cli_wall_ms"] = {"each_p50": pct(seq, 0.5), "each_p95": pct(seq, 0.95), "each_max": max(seq) if seq else None, "all_at_once_p50": pct(par, 0.5), "all_at_once_max": max(par) if par else None}

reads, waits = [], []
dm = f"{out}/{unit}-daemon.jsonl"
if os.path.exists(dm):
    for line in open(dm):
        try:
            m = json.loads(line)
        except ValueError:
            continue
        if m.get("m") == "arias.read" and m.get("form") == "@arias":
            reads.append(m)
        if m.get("m") == "arias.wait":
            waits.append(m["ms"])
new = [m["ms"] for m in reads if m.get("new")]
old = [m["ms"] for m in reads if not m.get("new")]
summary["daemon_arias_read_ms"] = {
    "new_view_p50": pct(new, 0.5),
    "new_view_p95": pct(new, 0.95),
    "existing_view_p50": pct(old, 0.5),
    "reads": len(reads),
    "served_shared": sum(1 for m in reads if m.get("shared")),
    "max": max((m["ms"] for m in reads), default=None),
}
summary["daemon_lock_wait_ms"] = {"p50": pct(waits, 0.5), "p95": pct(waits, 0.95), "max": max(waits, default=None), "n": len(waits)}
summary["stalls_captured"] = sorted(os.path.basename(f) for f in glob.glob(f"{out}/{unit}-stall-*.goroutines"))
json.dump(summary, open(f"{out}/{unit}-summary.json", "w"), indent=1)
print(json.dumps(summary, indent=1))
