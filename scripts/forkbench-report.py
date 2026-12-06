import json
import os
import statistics
import sys


def pct(xs, p):
    if not xs:
        return float("nan")
    xs = sorted(xs)
    k = max(0, min(len(xs) - 1, round(p / 100 * (len(xs) - 1))))
    return xs[k]


def main():
    out = sys.argv[1]
    rows = [json.loads(l) for l in open(os.path.join(out, "forks.jsonl")) if l.strip()]
    print(open(os.path.join(out, "parent.txt")).read().strip())
    print(f"{'kind':10} {'phase':6} {'n':>3} {'fail':>4} {'p50 ms':>8} {'p95 ms':>8} {'max ms':>8} {'load':>5}")
    for kind in ("floor", "cold", "short", "tail", "interior", "flat", "root", "form", "succession"):
        for phase in ("idle", "busy"):
            sel = [r for r in rows if r["kind"] == kind and r["phase"] == phase]
            if not sel:
                continue
            ok = [r["ms"] for r in sel if r["rc"] == 0]
            fail = len(sel) - len(ok)
            load = statistics.mean(r["load"] for r in sel)
            print(f"{kind:10} {phase:6} {len(sel):3} {fail:4} {pct(ok, 50):8.0f} {pct(ok, 95):8.0f} {max(ok) if ok else float('nan'):8.0f} {load:5.1f}")
    ap = os.path.join(out, "appends.jsonl")
    if os.path.exists(ap):
        turns = [json.loads(l)["ms"] for l in open(ap) if l.strip()]
        if turns:
            print(f"parent turns during busy: n={len(turns)} p50={pct(turns, 50):.0f} ms p95={pct(turns, 95):.0f} ms max={max(turns)} ms")
    mp = os.path.join(out, "marks.jsonl")
    if os.path.exists(mp):
        spans = {}
        for l in open(mp):
            try:
                m = json.loads(l)
            except ValueError:
                continue
            if m.get("proc") != "angelus" or "ms" not in m or not m["m"].startswith(("fork.", "succeed.")):
                continue
            key = m["m"] + ("/" + str(m["step"]) if "step" in m else "") + ("/" + str(m["part"]) if "part" in m else "") + ("/interior" if m.get("interior") else "")
            spans.setdefault(key, []).append(m["ms"])
        for key in sorted(spans):
            xs = spans[key]
            print(f"mark {key:32} n={len(xs):4} p50={pct(xs, 50):6.1f} p95={pct(xs, 95):6.1f} max={max(xs):7.1f}")
    fails = [r for r in rows if r["rc"] != 0]
    for r in fails[:5]:
        print("FAIL", r["kind"], r["phase"], r["out"][-200:])
    return 0


if __name__ == "__main__":
    sys.exit(main())
