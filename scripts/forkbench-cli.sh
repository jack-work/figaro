#!/usr/bin/env bash
set -uo pipefail

usage() {
  cat >&2 <<'EOF'
forkbench-cli.sh <tag> <outdir> [runs]

End-to-end fork latency at the CLI against an isolated snapshot of the real
store (scripts/devpane.sh, the .#snapshot shell, a fake provider). Every fork
kind is timed idle and while the parent takes turns back to back. One JSON
line per fork goes to <outdir>/forks.jsonl, parent appends during the busy
phase to <outdir>/appends.jsonl, the daemon's marks to <outdir>/marks.jsonl.
Run it under flock /tmp/figaro-bench.lock.
EOF
  exit 2
}

TAG="${1:-}"; OUT="${2:-}"; RUNS="${3:-15}"
[ -n "$TAG" ] && [ -n "$OUT" ] || usage
mkdir -p "$OUT" || exit 1
OUT="$(cd "$OUT" && pwd)"

unset FIGARO_NO_SELF_SPAWN FIGARO_ARIA FIGARO_NO_BIND
export DP_SHELL=".#snapshot"
export FIGARO_SNAPSHOT_ARIAS="${FIGARO_SNAPSHOT_ARIAS:-60}"
export FIGARO_SNAPSHOT_MAX_MB="${FIGARO_SNAPSHOT_MAX_MB:-1500}"

source "$(dirname "$0")/devpane.sh"
dp_init "fork-$TAG" || exit 1

case "$DP_DIR/run" in
  /run/user/*) echo "forkbench: runtime dir $DP_DIR/run is a real one, refusing" >&2; exit 1 ;;
esac
while IFS= read -r v; do
  case "$v" in
    FIGARO_RUNTIME_DIR=/run/user/1000/figaro) echo "forkbench: refusing the real runtime dir" >&2; exit 1 ;;
  esac
done < <(dp_env)

dp_daemon_env() {
  local -a e=(); local v
  while IFS= read -r v; do e+=("$v"); done < <(dp_env)
  env -u FIGARO_ARIA -u FIGARO_NO_BIND -u FIGARO_NO_SELF_SPAWN "${e[@]}" FIGARO_MARKS="$OUT/marks.jsonl" "$DP_FIG" "$@"
}

dp_daemon_env status >/dev/null 2>&1 || true
dp_daemon_env ls -j > "$OUT/ls.json" 2>/dev/null || { echo "forkbench: daemon did not answer" >&2; exit 1; }
dp_daemon_env form ls -j > "$OUT/forms.json" 2>/dev/null || true

PARENT="$(python3 "$(dirname "$0")/forkbench-pick.py" "$OUT/ls.json" "$OUT/forms.json")" || exit 1
read -r PID_ PALL POWN PDEPTH PROLE <<<"$PARENT"

PTURNS="$(dp_daemon_env fork "$PID_:999999999" --stay -j 2>&1 | grep -o 'turns 1\.\.[0-9]*' | head -1 | sed 's/.*\.\.//')"
[ -n "$PTURNS" ] || { echo "forkbench: could not read the parent's turn range" >&2; exit 1; }
echo "forkbench: parent $PID_ turns=$PTURNS (with ancestry $PALL) depth=$PDEPTH role=$PROLE" | tee "$OUT/parent.txt"
dp_daemon_env set --id "$PID_" system.provider '"gateway"' >/dev/null
dp_daemon_env set --id "$PID_" system.model '"auto"' >/dev/null
printf 'ok\n' | dp_reply default

now_ms() { date +%s%3N; }
fork_once() {
  local kind="$1" phase="$2"; shift 2
  local t0 t1 out rc
  t0="$(now_ms)"
  out="$(dp_daemon_env "$@" 2>&1)"; rc=$?
  t1="$(now_ms)"
  python3 - "$kind" "$phase" "$((t1 - t0))" "$rc" "$(cat /proc/loadavg | cut -d' ' -f1)" "$out" >> "$OUT/forks.jsonl" <<'EOF'
import json, sys
kind, phase, ms, rc, load, out = sys.argv[1:7]
print(json.dumps({"kind": kind, "phase": phase, "ms": int(ms), "rc": int(rc), "load": float(load), "out": out[-300:]}))
EOF
}

succession_once() {
  local phase="$1" heir seat
  heir="$(dp_daemon_env fork "$PID_" --stay -j 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin)["alternative"])')" || return
  seat="$(dp_daemon_env form new -S name=forkbench-seat -S "target-aria=\"$heir\"" -j 2>/dev/null | python3 -c 'import json,sys;d=json.load(sys.stdin);print(d.get("form_id") or d.get("id"))')" || return
  fork_once succession "$phase" succeed "$seat" --stay -j -S 'system.provider="gateway"' -S 'system.model="auto"' -- go
}

run_kinds() {
  local phase="$1" i
  local interior=$(( PTURNS / 2 + 1 ))
  [ "$interior" -lt 1 ] && interior=1
  for i in $(seq "$RUNS"); do
    fork_once floor "$phase" status "$PID_" -j
    fork_once tail "$phase" fork "$PID_" --stay -j
    fork_once interior "$phase" fork "$PID_:$interior" --stay -j
    if [ "$POWN" -gt 1 ]; then
      fork_once flat "$phase" fork "$PID_:1" --stay -j
    fi
    fork_once root "$phase" new -j
    if [ -n "$PROLE" ] && [ "$PROLE" != "-" ]; then
      fork_once form "$phase" form fork "$PROLE" -S name=forkbench -j
    fi
    succession_once "$phase"
  done
}

cold_forks() {
  local id
  python3 - "$OUT/ls.json" "$PID_" "$RUNS" > "$OUT/cold.txt" <<'PY'
import json, sys
arias = json.load(open(sys.argv[1]))
skip, n = sys.argv[2], int(sys.argv[3])
live = [a for a in arias if a.get("kind") == "conversation" and not a.get("reaped_at") and not a.get("retired_at") and a["id"] != skip]
live.sort(key=lambda a: -a.get("turn_count", 0))
for a in live[:n]:
    print(a["id"])
PY
  while IFS= read -r id; do
    fork_once cold idle fork "$id" --stay -j
  done < "$OUT/cold.txt"
}

short_forks() {
  local short i
  short="$(dp_daemon_env new -j 2>/dev/null | python3 -c 'import json,sys;print(json.load(sys.stdin)["aria_id"])')" || return
  dp_daemon_env set --id "$short" system.provider '"gateway"' >/dev/null
  dp_daemon_env set --id "$short" system.model '"auto"' >/dev/null
  dp_daemon_env send --id "$short" -- "one" >/dev/null 2>&1
  for i in $(seq "$RUNS"); do
    fork_once short idle fork "$short" --stay -j
  done
}

crowd_member() {
  local out id
  out="$(dp_daemon_env new -j 2>"$OUT/crowd-new.err")" || { echo "forkbench: crowd member not created: $(cat "$OUT/crowd-new.err")" >&2; return 1; }
  id="$(printf '%s' "$out" | python3 -c 'import json,sys;print(json.load(sys.stdin)["aria_id"])')" || { echo "forkbench: crowd member not created: $out $(cat "$OUT/crowd-new.err")" >&2; return 1; }
  dp_daemon_env set --id "$id" system.provider '"gateway"' >/dev/null || return 1
  dp_daemon_env set --id "$id" system.model '"auto"' >/dev/null || return 1
  printf '%s\n' "$id"
}
crowd() {
  local id="$1" n=0
  while [ -e "$OUT/.crowd" ]; do
    dp_daemon_env send --id "$id" -- "crowd $n" >/dev/null 2>>"$OUT/crowd.err"
    n=$((n + 1))
  done
}
lister() {
  while [ -e "$OUT/.crowd" ]; do
    dp_daemon_env ls -j >/dev/null 2>>"$OUT/crowd.err"
  done
}
CROWD_PIDS=()
if [ "${FORKBENCH_CROWD:-0}" -gt 0 ]; then
  CROWD_IDS=()
  for _ in $(seq "$FORKBENCH_CROWD"); do
    id="$(crowd_member)" || exit 1
    CROWD_IDS+=("$id")
  done
  touch "$OUT/.crowd"
  for id in "${CROWD_IDS[@]}"; do crowd "$id" & CROWD_PIDS+=($!); done
  lister & CROWD_PIDS+=($!)
  echo "forkbench: crowd of ${#CROWD_IDS[@]} arias taking turns and one lister" | tee -a "$OUT/parent.txt"
  sleep 2
fi

cold_forks
short_forks
run_kinds idle

busy() {
  local n=0 t0 t1
  while [ -e "$OUT/.busy" ]; do
    t0="$(now_ms)"
    dp_daemon_env send --id "$PID_" -- "turn $n" >/dev/null 2>&1
    t1="$(now_ms)"
    printf '{"turn":%d,"ms":%d}\n' "$n" "$((t1 - t0))" >> "$OUT/appends.jsonl"
    n=$((n + 1))
  done
}
touch "$OUT/.busy"
busy &
BUSY=$!
sleep 2
run_kinds busy
rm -f "$OUT/.busy"
wait "$BUSY"

profile_kind() {
  local kind="$1"; shift
  local sock i
  sock="$(dp_daemon_env doctor pprof on 2>/dev/null | awk '/^pprof/ {print $2}')"
  [ -S "$sock" ] || { echo "forkbench: no pprof socket" >&2; return; }
  curl -s --unix-socket "$sock" -o "$OUT/cpu-$kind.pprof" "http://x/debug/pprof/profile?seconds=8" &
  local c=$!
  for i in $(seq 40); do dp_daemon_env "$@" >/dev/null 2>&1; done
  wait "$c"
  dp_daemon_env doctor pprof off >/dev/null 2>&1
}

if [ -n "${FORKBENCH_PROFILE:-}" ]; then
  profile_kind interior fork "$PID_:$(( PTURNS / 2 + 1 ))" --stay -j
  profile_kind tail fork "$PID_" --stay -j
fi

if [ "${#CROWD_PIDS[@]}" -gt 0 ]; then
  rm -f "$OUT/.crowd"
  wait "${CROWD_PIDS[@]}"
fi

python3 "$(dirname "$0")/forkbench-report.py" "$OUT" | tee "$OUT/report.txt"
dp_down
