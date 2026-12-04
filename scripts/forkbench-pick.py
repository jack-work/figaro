import json
import sys


def main():
    arias = json.load(open(sys.argv[1]))
    try:
        forms = json.load(open(sys.argv[2]))
    except (OSError, ValueError):
        forms = []
    by_id = {a["id"]: a for a in arias}
    by_trunk = {a.get("trunk", a["id"]): a for a in arias}

    def depth(a):
        d, seen = 0, set()
        p = a.get("parent") or ""
        while p and not p.startswith("@") and p != "null" and p not in seen:
            seen.add(p)
            nxt = by_id.get(p) or by_trunk.get(p)
            if nxt is None:
                break
            d += 1
            p = nxt.get("parent") or ""
        return d

    live = [a for a in arias if a.get("kind") == "conversation" and not a.get("reaped_at") and not a.get("retired_at")]
    if not live:
        print("forkbench-pick: no live conversation in the snapshot", file=sys.stderr)
        return 1
    best = max(live, key=lambda a: (depth(a), a.get("turn_count", 0)))
    role = "-"
    for f in forms:
        if f.get("name") and f.get("kind") == "form":
            role = f["id"]
            break
    turns = best.get("turn_count", 0)
    own = 2 if depth(best) > 0 else 1
    print(best["id"], turns, own, depth(best), role)
    return 0


if __name__ == "__main__":
    sys.exit(main())
