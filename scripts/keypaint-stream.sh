#!/usr/bin/env bash
set -uo pipefail

UNIT=${1:?unit}
REPO=${2:?repo-dir}
OUT=${3:?out-dir}
TURNS=${TURNS:-80}
KEYS=${KEYS:-60}
KEY_MS=${KEY_MS:-200}
PACE=${PACE:-0.05}
PANE_W=${PANE_W:-160}
PANE_H=${PANE_H:-45}
RESIZE_TO=${RESIZE_TO:-}
DAEMON_FIG=${DAEMON_FIG:-}
SNAP=${SNAP:-}
SNAP_ARIA=${SNAP_ARIA:-}
STREAM=${STREAM:-1}

unset FIGARO_NO_SELF_SPAWN FIGARO_ARIA FIGARO_NO_BIND
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mkdir -p "$OUT"
cd "$REPO" || exit 2
source "$HERE/devpane.sh"

dp_init "$UNIT" || exit 2
case "$DP_DIR/run" in
  /var/tmp/devpane-*/run) : ;;
  *) echo "keypaint: runtime dir $DP_DIR/run is not a devpane dir" >&2; exit 2 ;;
esac
[ "$DP_DIR/run" != /run/user/1000/figaro ] || { echo "keypaint: runtime dir is the real daemon's" >&2; exit 2; }

if [ -n "$SNAP" ]; then
  mkdir -p "$DP_DIR/state" && cp -a "$SNAP" "$DP_DIR/state/arias" || exit 2
  echo "keypaint: store copied from $SNAP"
fi

python3 - "$DP_DIR/replies/default.md" <<'PY'
import sys
para = ("A reply long enough to wrap, with `inline code`, **strong text**, a "
        "[link](https://example.com/some/long/path/segment), and prose that keeps going. ")
out = []
for i in range(6):
    out.append("## Section %d\n" % i)
    out.append(para * 3 + "\n")
    out.append("- item one, long enough to wrap onto a second line at narrow widths\n- item two\n- item three with `code`\n")
    out.append("```go\nfunc example%d(x int) int {\n\treturn x * %d\n}\n```\n" % (i, i + 2))
open(sys.argv[1], "w").write("\n".join(out))
PY

if [ -n "$DAEMON_FIG" ]; then
  env -u FIGARO_ARIA -u FIGARO_NO_BIND $(dp_env) "$DAEMON_FIG" new -j >/dev/null 2>&1 || { echo "keypaint: the older daemon did not start" >&2; exit 2; }
  for p in $(dp_daemons); do echo "keypaint: daemon pid $p runs $(readlink -f /proc/$p/exe)"; done
fi
if [ -n "$SNAP_ARIA" ]; then
  ARIA=$SNAP_ARIA
  TURNS=0
else
  ARIA=$(dp_new)
fi
[ -n "$ARIA" ] || { echo "keypaint: no aria" >&2; exit 2; }
for i in $(seq "$TURNS"); do
  dp_fig send -f --id "$ARIA" -- "turn $i: go on" >/dev/null 2>&1 || { echo "keypaint: send $i failed" >&2; exit 2; }
  dp_wait_idle "$ARIA" || exit 2
done
echo "keypaint: seeded $TURNS turns on $ARIA"

marks="$OUT/$UNIT-marks.jsonl"
: > "$marks"
dp_pane "$PANE_W" "$PANE_H" k >/dev/null || exit 2
dp_run "exec env FIGARO_MARKS=$marks figaro listen $ARIA"
sleep 4
dp_stable >/dev/null 2>&1

if [ "$STREAM" = 1 ]; then
  dp_pace "$PACE"
  dp_fig send -f --id "$ARIA" -- "stream slowly" >/dev/null 2>&1
  sleep 1.5
fi
[ -n "$RESIZE_TO" ] && { dp_resize ${RESIZE_TO/x/ } >/dev/null; sleep 0.3; }
t0=$(date +%s%N)
for i in $(seq "$KEYS"); do
  if (( (i / 10) % 2 )); then dp_key j; else dp_key k; fi
  sleep "$(python3 -c "print($KEY_MS/1000)")"
done
t1=$(date +%s%N)
state=$(dp_fig status "$ARIA" -j 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin).get("state",""))')
echo "keypaint: keys sent; aria state at end: $state (want active: keys must land during the stream)"
if [ "$STREAM" = 1 ]; then
  dp_pace 0
  dp_wait_idle "$ARIA" >/dev/null 2>&1
fi

python3 - "$marks" "$t0" "$t1" "$OUT/$UNIT-result.json" <<'PY'
import json, sys
marks, t0, t1, out = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4]
ms = []
for line in open(marks):
    try:
        m = json.loads(line)
    except ValueError:
        continue
    if m.get("m") == "key.paint" and m.get("view") == "transcript" and t0 <= m.get("t", 0) <= t1 + 2_000_000_000:
        ms.append(float(m["ms"]))
ms.sort()
def q(p):
    return ms[min(len(ms) - 1, int(p * len(ms)))] if ms else None
res = {"n": len(ms), "p50": q(0.5), "p95": q(0.95), "max": ms[-1] if ms else None, "over100": sum(1 for x in ms if x > 100)}
json.dump(res, open(out, "w"))
print("keypaint:", json.dumps(res))
PY
dp_down
