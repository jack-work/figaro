#!/usr/bin/env bash
# THE PAGER'S COST OF A RESIZE STORM, in a real pty, against a fake provider.
#
#   scripts/resize-storm.sh <unit> <repo-dir> <out-dir>
#
# <repo-dir> is a figaro checkout whose dev shell supplies the binary under test
# (run it once for the base checkout and once for the head, then compare the two
# result files with scripts/resize-storm-compare.py). Everything runs through
# scripts/devpane.sh: private tmux socket, isolated store, config, hush and
# runtime dir, a local fake gateway, and no real model.
#
# A run is one pager: start it on a 400-turn-style transcript, then
#   storm   60 different widths in about 3 s, then wait for the last paint
#   toggle  full screen <-> split, 20 round trips
# and the numbers are pager CPU from /proc/<pid>/stat, the marks the pager
# writes (FIGARO_MARKS), and peak RSS.
set -uo pipefail

UNIT=${1:?unit}
REPO=${2:?repo-dir}
OUT=${3:?out-dir}
RUNS=${RUNS:-10}
TURNS=${TURNS:-150}
STORM_WIDTHS=${STORM_WIDTHS:-60}
STORM_MS=${STORM_MS:-50}
ROUNDTRIPS=${ROUNDTRIPS:-20}
FULL_W=${FULL_W:-200}
SPLIT_W=${SPLIT_W:-100}
PANE_H=${PANE_H:-50}
REPLY_REPEAT=${REPLY_REPEAT:-1}

unset FIGARO_NO_SELF_SPAWN FIGARO_ARIA FIGARO_NO_BIND
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mkdir -p "$OUT"
cd "$REPO" || exit 2
source "$HERE/devpane.sh"

dp_init "$UNIT" || exit 2

case "$DP_DIR/run" in
  /var/tmp/devpane-*/run) : ;;
  *) echo "storm: runtime dir $DP_DIR/run is not a devpane dir" >&2; exit 2 ;;
esac
[ "$DP_DIR/run" != /run/user/1000/figaro ] || { echo "storm: runtime dir is the real daemon's" >&2; exit 2; }
python3 - "$DP_DIR/replies/default.md" "$REPLY_REPEAT" <<'EOF'
import sys
para = ("A reply long enough to wrap at every width in the storm, with `inline code`, "
        "**strong text**, a [link](https://example.com/some/long/path/segment), and prose that "
        "keeps going so the renderer has real work at sixty columns and at two hundred. ")
out = []
for i in range(3 * int(sys.argv[2])):
    out.append("## Section %d\n" % i)
    out.append(para * 2 + "\n")
    out.append("- item one of the list, which is also long enough to wrap onto a second line at narrow widths\n- item two\n- item three with `code`\n")
    out.append("```go\nfunc example%d(x int) int {\n\treturn x * %d\n}\n```\n" % (i, i + 2))
open(sys.argv[1], "w").write("\n".join(out))
EOF

ARIA=$(dp_new)
[ -n "$ARIA" ] || { echo "storm: no aria" >&2; dp_down; exit 2; }
echo "storm: seeding $TURNS turns on $ARIA"
for i in $(seq "$TURNS"); do
  dp_fig send -f --id "$ARIA" -- "turn $i: go on" >/dev/null 2>&1 || { echo "storm: send $i failed" >&2; dp_down; exit 2; }
  dp_wait_idle "$ARIA" || { dp_down; exit 2; }
done
reqs=$(wc -l < "$DP_DIR/requests.jsonl")
echo "storm: fake provider served $reqs requests"

pager_pid() {
  local p
  for p in /proc/[0-9]*; do
    [ -r "$p/cmdline" ] || continue
    if tr '\0' ' ' < "$p/cmdline" 2>/dev/null | grep -q "figaro listen $ARIA"; then
      if tr '\0' '\n' < "$p/environ" 2>/dev/null | grep -qx "FIGARO_RUNTIME_DIR=$DP_DIR/run"; then
        echo "${p#/proc/}"; return 0
      fi
    fi
  done
  return 1
}

cpu_ticks() { awk '{print $14 + $15}' "/proc/$1/stat"; }
now_ns() { date +%s%N; }

widths_for_storm() {
  python3 - "$STORM_WIDTHS" <<'EOF'
import sys
n = int(sys.argv[1])
print(" ".join(str(80 + (i * 37) % 121) for i in range(n)))
EOF
}

STORM_LIST=$(widths_for_storm)

run_one() {
  local r=$1 profile=${2:-0} marks="$OUT/$UNIT-marks-$r.jsonl" pid t0 t1 c0 c1 w rss
  : > "$marks"
  dp_pane "$FULL_W" "$PANE_H" "r$r" >/dev/null || return 1
  local storm_ticks toggles=""
  if [ "${DRIVER:-tmux}" = pty ]; then
    local res="$OUT/$UNIT-pty-$r.json" i
    rm -f "$res"
    dp_run "exec env FIGARO_MARKS=$marks python3 $HERE/resize-storm-pty.py $res $STORM_MS $FULL_W $SPLIT_W $PANE_H $ROUNDTRIPS 0 $STORM_LIST -- figaro listen $ARIA"
    for i in $(seq 600); do [ -s "$res" ] && break; sleep 1; done
    [ -s "$res" ] || { echo "storm: no pty result" >&2; return 1; }
    t0=$(python3 -c "import json;print(json.load(open('$res'))['storm_start_ns'])")
    t1=$(python3 -c "import json;print(json.load(open('$res'))['storm_end_ns'])")
    storm_ticks=$(python3 -c "import json;print(json.load(open('$res'))['storm_cpu_ms']//10)")
    toggles=$(python3 -c "import json;print(' '.join('%d,%d'%(a//10,b//10) for a,b in json.load(open('$res'))['toggle_cpu_ms']))")
    rss=$(python3 -c "import json;print(json.load(open('$res'))['peak_rss_kb'])")
    pid=0
  else
  dp_run "exec env FIGARO_MARKS=$marks figaro listen $ARIA"
  sleep 4
  dp_stable >/dev/null 2>&1
  pid=$(pager_pid) || { echo "storm: pager pid not found" >&2; return 1; }
  [ "$profile" = 1 ] && kill -USR2 "$pid"
  sleep 1
  c0=$(cpu_ticks "$pid"); t0=$(now_ns)
  python3 "$HERE/resize-storm-drive.py" "$DP_SOCK" "$DP_SESS" "$PANE_H" "$STORM_MS" $STORM_LIST > "$OUT/$UNIT-drive-$r.json"
  t1=$(now_ns)
  sleep 2.5
  c1=$(cpu_ticks "$pid")
  storm_ticks=$((c1 - c0))
  local k a b
  for k in $(seq "$ROUNDTRIPS"); do
    a=$(cpu_ticks "$pid"); dp_resize "$SPLIT_W" "$PANE_H" >/dev/null; sleep 0.7
    b=$(cpu_ticks "$pid"); dp_resize "$FULL_W" "$PANE_H" >/dev/null; sleep 0.7
    local c=$(cpu_ticks "$pid")
    toggles="$toggles $((b - a)),$((c - b))"
  done
  local rss
  rss=$(awk '/VmHWM/{print $2}' "/proc/$pid/status")
  fi
  python3 - "$marks" "$t0" "$t1" "$storm_ticks" "$rss" "$toggles" "$OUT/$UNIT-run-$r.json" <<'EOF'
import json, sys
marks, t0, t1, ticks, rss, toggles, out = sys.argv[1:8]
t0, t1 = int(t0), int(t1)
frames = []
events = []
settles = []
for line in open(marks):
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if m.get("m") == "frame":
        frames.append(m["t"])
    elif m.get("m") == "resize.event":
        events.append(m["t"])
    elif m.get("m") == "resize.settle":
        settles.append(m)
in_storm = [t for t in frames if t0 <= t <= t1]
after = [t for t in frames if t1 < t <= t1 + 2_400_000_000]
settle_ms = (max(after) - t1) / 1e6 if after else None
first_ms = (min(after) - t1) / 1e6 if after else None
ev = [t for t in events if t0 <= t <= t1 + 2_400_000_000]
gaps = sorted((b - a) / 1e6 for a, b in zip(ev, ev[1:]))
def pct(xs, q):
    return xs[min(len(xs) - 1, round(q * (len(xs) - 1)))] if xs else None
st = [m for m in settles if t0 <= m["t"] <= t1 + 2_400_000_000]
last_event = max(ev) if ev else None
after_last = [t for t in frames if last_event is not None and t > last_event]
tg = [tuple(int(x) for x in p.split(",")) for p in toggles.split()]
json.dump({
    "storm_cpu_ms": int(ticks) * 10,
    "frames_in_storm": len(in_storm),
    "frames_after_last_resize": len(after),
    "settle_ms": settle_ms,
    "first_frame_after_ms": first_ms,
    "events": len(ev),
    "settles": len(st),
    "events_per_settle": (len(ev) / len(st)) if st else None,
    "event_gap_ms_p50": pct(gaps, 0.5),
    "event_gap_ms_p95": pct(gaps, 0.95),
    "last_event_to_first_frame_ms": ((min(after_last) - last_event) / 1e6) if after_last else None,
    "last_event_to_last_frame_ms": ((max(after_last) - last_event) / 1e6) if after_last else None,
    "peak_rss_kb": int(rss),
    "toggle_cpu_ms": [[a * 10, b * 10] for a, b in tg],
}, open(out, "w"))
print(out, open(out).read())
EOF
  [ "$pid" != 0 ] && kill "$pid" 2>/dev/null
  dp_tmux kill-session -t "$DP_SESS" 2>/dev/null
}

uptime | sed 's/^/storm: load /'
for r in $(seq "$RUNS"); do
  run_one "$r" 0 || echo "storm: run $r failed" >&2
done
[ "${DRIVER:-tmux}" = pty ] || run_one profile 1 || echo "storm: profile run failed" >&2
cp "$DP_DIR"/state/freeze/cpu-*.pprof "$OUT/" 2>/dev/null
for f in "$OUT"/cpu-*.pprof; do [ -e "$f" ] && mv "$f" "$OUT/$UNIT-$(basename "$f")"; done
uptime | sed 's/^/storm: load end /'
dp_down
