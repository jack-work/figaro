#!/usr/bin/env python3
"""form-move-proto: moving a form between two stores (proposals/durable-forms.md, step 0).

Two throwaway figaro daemons on one machine stand for stores A and B (isolated FIGARO_STATE_DIR/RUNTIME_DIR/CONFIG_DIR;
never a real store). No figaro binary change: ownership, fence, cut and forwarding are a client protocol over the stock
form verbs (form new, set --if-version, state show -j/--version, form log -j). Keys live under `place.` (never `system.`).

  place.owner   node that owns the form            (written on the new owner as its first owned write)
  place.epoch   ownership epoch
  place.lock    {"to","epoch","until"}           (fence on the old owner: writers back off with a retryable MOVING)
  place.moved   {"to","form","epoch"}            (tombstone on the old owner after the cut)

Rows (each GREEN, and RED with --break <row> to show the check fails for the right reason):
  R1 pre-copy + fence + cut of a 1,000-key form under a 5 writes/s writer: fenced window < 500 ms, zero lost or
     duplicated writes (B's value history = A's up to the cut, then continues on B).
  R2 a write during the fence gets MOVING, retries, and lands on B.
  R3 B killed mid-cut: A rolls back (clears the lock, stays owner), no write lost.
  R4 a write stamped with a stale epoch is refused after the cut.
  R5 restart B's daemon after the cut: the form reads back byte-equal.
Exit 0 = every requested row as expected; prints one JSON line per row.
"""
import argparse, json, os, re, shutil, subprocess, sys, tempfile, threading, time

FIG = os.environ.get("FIGARO_BIN") or shutil.which("figaro") or "figaro"


class Moving(Exception):
    pass


class Refused(Exception):
    pass


class Node:
    def __init__(self, name, root):
        self.name = name
        self.dir = os.path.join(root, name)
        self.env = dict(os.environ)
        for k, sub in (("HOME", "home"), ("FIGARO_STATE_DIR", "state"), ("FIGARO_RUNTIME_DIR", "run"), ("FIGARO_CONFIG_DIR", "config")):
            p = os.path.join(self.dir, sub)
            os.makedirs(p, exist_ok=True)
            self.env[k] = p

    def fig(self, *args, check=True, timeout=60):
        r = subprocess.run([FIG, *args], env=self.env, capture_output=True, text=True, timeout=timeout)
        if check and r.returncode != 0:
            raise RuntimeError(f"{self.name}: figaro {' '.join(args)}: {r.stderr.strip() or r.stdout.strip()}")
        return r

    def new_form(self, seed):
        r = self.fig("form", "new", "-j", "-S", seed)
        return json.loads(r.stdout.strip().splitlines()[-1])["form_id"]

    def show(self, fid):
        return json.loads(self.fig("state", "show", "--id", fid, "-j").stdout)

    def raw(self, fid):
        return self.fig("state", "show", "--id", fid, "-j").stdout

    def version(self, fid):
        return int(self.fig("state", "show", "--id", fid, "--version").stdout.strip())

    def set(self, fid, key, value, if_version=None):
        args = ["set", "--id", fid]
        if if_version is not None:
            args += ["--if-version", str(if_version)]
        r = self.fig(*args, key, json.dumps(value), check=False)
        if r.returncode != 0 or "error" in r.stderr:
            msg = (r.stderr or r.stdout).strip()
            if "form moved" in msg:
                return None  # lost the race: caller re-reads
            raise RuntimeError(f"{self.name} set {key}: {msg}")
        return r

    def log(self, fid, since=0):
        r = self.fig("form", "log", fid, "-j", "--since", str(since))
        return [json.loads(l) for l in r.stdout.splitlines() if l.strip()]

    def stop(self):
        self.fig("stop", "--force", check=False, timeout=60)


def leaf_sets(patch, prefix=""):
    """Flatten one form-log patch into (dotted key, value) sets; deletes as (key, None). Enough for this prototype's writer."""
    out = []
    obj = patch.get("object", {}) if isinstance(patch, dict) else {}
    for k, v in (obj.get("Set") or {}).items():
        out.append((prefix + k, v))
    for k, v in (obj.get("Update") or {}).items():
        out += leaf_sets(v, prefix + k + ".")
    for k in (obj.get("Delete") or []):
        out.append((prefix + k, None))
    return out


class Mover:
    """The migration protocol (design s3) between A (owner) and B, for one form."""

    def __init__(self, a, b, fid, brk=None):
        self.a, self.b, self.fid, self.brk = a, b, fid, brk
        self.bid = None
        self.mirrored = 0     # last A version replayed into B
        self.tail = None
        self.stop_mirror = threading.Event()
        self.lock = threading.Lock()

    def precopy_start(self):
        st = self.a.show(self.fid)
        v = self.a.version(self.fid)
        st.pop("place", None)
        self.bid = self.b.new_form("place.mirror_of=" + json.dumps(self.fid))
        batch_set(self.b, self.bid, flatten(st))
        self.mirrored = v
        if self.brk == "R1-nocatchup":   # RED: no pre-copy stream, B keeps only the seed snapshot
            return None
        self.tail = threading.Thread(target=self._tail, daemon=True)
        self.tail.start()
        return self.tail

    def _tail(self):
        while not self.stop_mirror.is_set():
            self.catch_up()
            time.sleep(0.05)

    def catch_up(self):
        with self.lock:
            for rec in self.a.log(self.fid, self.mirrored):
                for k, val in leaf_sets(rec["patch"]):
                    if k.startswith("place."):
                        continue
                    if val is None:
                        self.b.fig("state", "delete", "--id", self.bid, k)
                    else:
                        self.b.set(self.bid, k, val)
                self.mirrored = rec["version"]

    def migrate(self, lock_ttl=5.0, kill_b=None):
        """FENCE then CUT. Returns (fenced_ms, outcome). outcome: 'moved' or 'rolled-back'."""
        epoch = int(self.a.show(self.fid).get("place", {}).get("epoch", 1))
        t0 = time.monotonic()
        if self.brk != "R2-nofence":
            r = self.a.set(self.fid, "place.lock", {"to": self.b.name, "epoch": epoch + 1, "until": time.time() + lock_ttl})
            m = re.search(r"@(\d+)\s*$", (r.stdout + r.stderr).strip())   # "set k = v (figaro @handle) @<version>"
            vn = int(m.group(1)) if m else self.a.version(self.fid)
        else:
            vn = self.a.version(self.fid)
        if self.brk != "R1-nocatchup":
            while self.mirrored < vn:
                self.catch_up()
        if kill_b:
            kill_b()
        try:
            self.b.fig("state", "set", "--id", self.bid, f"place.owner={json.dumps(self.b.name)},place.epoch={epoch + 1}")
        except Exception:
            if self.brk != "R3-norollback":
                self.a.fig("state", "delete", "--id", self.fid, "place.lock")
            self.stop_mirror.set()
            if self.tail:
                self.tail.join(timeout=10)
            return (time.monotonic() - t0) * 1000, "rolled-back"
        self.a.set(self.fid, "place.moved", {"to": self.b.name, "form": self.bid, "epoch": epoch + 1})
        fenced = (time.monotonic() - t0) * 1000
        self.stop_mirror.set()
        if self.tail:
            self.tail.join(timeout=10)
        return fenced, "moved"


class Client:
    """A writer that follows the protocol: if-version writes, MOVING on a lock, forward on a tombstone, epoch stamped."""

    def __init__(self, nodes, fid, brk=None):
        self.nodes, self.fid, self.brk = nodes, fid, brk
        self.home, self.id, self.epoch = "A", fid, 1
        self.moving_seen = 0

    def write(self, key, value, epoch=None, deadline=10.0):
        end = time.monotonic() + deadline
        while time.monotonic() < end:
            n = self.nodes[self.home]
            st = n.show(self.id)
            place = st.get("place", {})
            stamp = epoch if epoch is not None else self.epoch
            moved = place.get("moved")
            if moved:
                if self.brk != "R4-noepoch" and stamp < moved["epoch"] and epoch is not None:
                    raise Refused(f"stale epoch {stamp} < {moved['epoch']} on {self.home}")
                if epoch is None:
                    self.home, self.id, self.epoch = moved["to"], moved["form"], moved["epoch"]
                    continue
            if moved and epoch is not None and self.brk == "R4-noepoch":
                n.set(self.id, key, value)   # RED: the old owner takes a stale-epoch write
                return self.home
            lock = place.get("lock")
            if lock and self.brk != "R2-ignorelock":
                self.moving_seen += 1     # MOVING (retryable) until the new owner confirms or the old owner rolls back
                time.sleep(0.05)
                continue
            if n.set(self.id, key, value, if_version=n.version(self.id)) is not None:
                return self.home
        raise Moving(f"{key}: no owner accepted the write within {deadline} s")


def flatten(d, prefix=""):
    out = {}
    for k, v in d.items():
        if isinstance(v, dict) and v:
            out.update(flatten(v, prefix + k + "."))
        else:
            out[prefix + k] = v
    return out


def history(node, fid, key_prefix="w."):
    """The ordered list of writer values (key=value) a form recorded."""
    seq = []
    for rec in node.log(fid, 0):
        for k, v in leaf_sets(rec["patch"]):
            if k.startswith(key_prefix):
                seq.append((k, v))
    return seq


def setup(root, keys):
    a, b = Node("A", root), Node("B", root)
    seed = {f"data.k{i:04d}": i for i in range(keys)}
    fid = a.new_form("place.owner=" + json.dumps("A") + ",place.epoch=1")
    batch_set(a, fid, seed)
    return a, b, fid


def batch_set(node, fid, kv, n=100):
    """Patch many keys in a few versions with the -S grammar (k=<json>, comma-separated; values here have no commas)."""
    items = [f"{k}={json.dumps(v)}" for k, v in sorted(kv.items())]
    for i in range(0, len(items), n):
        node.fig("state", "set", "--id", fid, ",".join(items[i:i + n]))


def run_writer(client, n, rate, out, stop):
    for i in range(n):
        if stop.is_set():
            break
        t = time.monotonic()
        try:
            where = client.write(f"w.{i:05d}", i)
            out.append((i, where))
        except Exception as e:
            out.append((i, f"ERR {e}"))
        time.sleep(max(0.0, 1.0 / rate - (time.monotonic() - t)))


def row_R1(root, brk):
    a, b, fid = setup(root, 1000)
    m = Mover(a, b, fid, brk)
    c = Client({"A": a, "B": b}, fid, brk)
    m.precopy_start()
    out, stop = [], threading.Event()
    w = threading.Thread(target=run_writer, args=(c, 40, 5, out, stop))
    w.start()
    time.sleep(4)
    fenced, outcome = m.migrate()
    w.join()
    a_hist = [x for x in history(a, fid)]
    b_hist = [x for x in history(b, m.bid)]
    written = [f"w.{i:05d}" for i, where in out if not str(where).startswith("ERR")]
    on_a = [k for k, _ in a_hist]
    on_b = [k for k, _ in b_hist]
    lost = [k for k in written if k not in on_b]
    dup = len(on_b) - len(set(on_b))
    prefix_ok = on_b[:len(on_a)] == on_a
    ok = outcome == "moved" and fenced < 500 and not lost and dup == 0 and prefix_ok
    return ok, {"fenced_ms": round(fenced, 1), "outcome": outcome, "writes": len(written), "on_a": len(on_a),
                "on_b": len(on_b), "lost": lost[:5], "dup": dup, "b_prefix_equals_a": prefix_ok, "moving_seen": c.moving_seen}


def row_R2(root, brk):
    a, b, fid = setup(root, 50)
    m = Mover(a, b, fid, None if brk != "R2-nofence" else brk)
    c = Client({"A": a, "B": b}, fid, brk)
    m.precopy_start()
    res = {}

    def during():
        time.sleep(0.2)
        res["where"] = c.write("w.fenced", "x")

    # hold the fence open 1.5 s so the write must meet it
    orig = m.catch_up

    def slow_catch_up():
        time.sleep(1.5)
        orig()
    m.catch_up = slow_catch_up
    t = threading.Thread(target=during)
    t.start()
    fenced, outcome = m.migrate()
    t.join()
    on_b = dict(history(b, m.bid))
    ok = res.get("where") == "B" and c.moving_seen > 0 and "w.fenced" in on_b
    return ok, {"outcome": outcome, "landed_on": res.get("where"), "moving_seen": c.moving_seen, "on_b": "w.fenced" in on_b}


def row_R3(root, brk):
    a, b, fid = setup(root, 50)
    m = Mover(a, b, fid, brk)
    c = Client({"A": a, "B": b}, fid, brk)
    m.precopy_start()
    c.write("w.before", 1)
    def kill_b():
        m.stop_mirror.set()
        b.stop()
        b.env["FIGARO_NO_SELF_SPAWN"] = "1"   # B stays dead: a later call must not respawn it
    fenced, outcome = m.migrate(lock_ttl=1.0, kill_b=kill_b)
    try:
        where = c.write("w.after", 2, deadline=4.0)
    except Exception as e:
        where = f"ERR {e}"
    st = a.show(fid)
    hist = dict(history(a, fid))
    ok = outcome == "rolled-back" and where == "A" and "w.before" in hist and "w.after" in hist and "lock" not in st.get("place", {})
    return ok, {"outcome": outcome, "after_write_on": where, "a_place": st.get("place")}


def row_R4(root, brk):
    a, b, fid = setup(root, 50)
    m = Mover(a, b, fid, brk)
    c = Client({"A": a, "B": b}, fid, brk)
    m.precopy_start()
    _, outcome = m.migrate()
    try:
        c.write("w.stale", "old", epoch=1, deadline=3.0)
        refused, why = False, "accepted"
    except Refused as e:
        refused, why = True, str(e)
    except Exception as e:
        refused, why = False, f"other: {e}"
    return refused and outcome == "moved", {"outcome": outcome, "stale_write": why}


def row_R5(root, brk):
    a, b, fid = setup(root, 1000)
    m = Mover(a, b, fid, brk)
    c = Client({"A": a, "B": b}, fid, brk)
    m.precopy_start()
    _, outcome = m.migrate()
    c.write("w.final", 1)
    before = b.raw(m.bid)
    b.stop()
    if brk == "R5-wipe":
        shutil.rmtree(b.env["FIGARO_STATE_DIR"])
        os.makedirs(b.env["FIGARO_STATE_DIR"])
    try:
        after = b.raw(m.bid)
    except Exception as e:
        after = f"ERR {e}"
    return outcome == "moved" and before == after, {"outcome": outcome, "bytes": len(before), "byte_equal": before == after}


ROWS = {"R1": row_R1, "R2": row_R2, "R3": row_R3, "R4": row_R4, "R5": row_R5}
BREAKS = {"R1": "R1-nocatchup", "R2": "R2-ignorelock", "R3": "R3-norollback", "R4": "R4-noepoch", "R5": "R5-wipe"}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--rows", default="R1,R2,R3,R4,R5")
    ap.add_argument("--red", action="store_true", help="run each row with its break: every row must FAIL")
    a = ap.parse_args()
    bad = 0
    for r in a.rows.split(","):
        root = tempfile.mkdtemp(prefix=f"fmp-{r}-")
        brk = BREAKS[r] if a.red else None
        t = time.monotonic()
        try:
            ok, info = ROWS[r](root, brk)
        except Exception as e:
            ok, info = False, {"exception": f"{type(e).__name__}: {e}"}
        finally:
            for n in ("A", "B"):
                node = Node(n, root)
                node.env["FIGARO_NO_SELF_SPAWN"] = "1"
                node.stop()
            shutil.rmtree(root, ignore_errors=True)
        expect = not a.red
        verdict = "PASS" if ok == expect and "exception" not in info else "FAIL"
        bad += verdict == "FAIL"
        print(json.dumps({"row": r, "mode": "red" if a.red else "green", "break": brk, "row_ok": ok, "verdict": verdict,
                          "secs": round(time.monotonic() - t, 1), **info}), flush=True)
    sys.exit(1 if bad else 0)


if __name__ == "__main__":
    main()
