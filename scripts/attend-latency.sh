#!/usr/bin/env bash
set -uo pipefail
unset FIGARO_NO_SELF_SPAWN FIGARO_ARIA FIGARO_NO_BIND
cd "$(dirname "$0")/.."
source scripts/devpane.sh

SNAP="${SNAP:-/var/tmp/attend-latency/store}"
OUT="${OUT:-/var/tmp/attend-latency/out}"
UNIT="${UNIT:-attend}"
LOCK=/tmp/figaro-bench.lock

mkdir -p "$OUT"

load() { cut -d' ' -f1-3 /proc/loadavg; }

fixture() {
  [ -d "$SNAP" ] || { figaro doctor snapshot "$SNAP" --arias 0 --max-mb 0 -j || return 1; }
}

setup() {
  fixture || return 1
  dp_init "$UNIT" || return 1
  case "$DP_DIR/run" in /run/user/*) dp_die "runtime dir is the live one"; return 1 ;; esac
  rm -rf "$DP_DIR/state/arias"
  cp -a --reflink=auto "$SNAP" "$DP_DIR/state/arias" || return 1
  export FIGARO_MARKS="$OUT/marks.jsonl"
  export FIGARO_PPROF=1
  : > "$FIGARO_MARKS"
}

assert_isolated() {
  local rd; rd="$(dp_env | sed -n 's/^FIGARO_RUNTIME_DIR=//p')"
  case "$rd" in "$DP_DIR"/*) ;; *) dp_die "FIGARO_RUNTIME_DIR $rd not under $DP_DIR"; return 1 ;; esac
  [ "$rd" != /run/user/1000/figaro ] || { dp_die "live runtime dir"; return 1; }
}

now_ns() { date +%s%N; }

pick() {
  dp_fig ls -j > "$OUT/ls.json" 2>/dev/null
  python3 scripts/attend-latency-pick.py "$OUT/ls.json" > "$OUT/targets.json"
}

restart_daemon() {
  dp_fig stop >/dev/null 2>&1
  sleep 1
  dp_fig ls -j >/dev/null 2>&1
}

wait_mark() {
  local pat="$1" from="$2" i
  for i in $(seq 240); do
    [ "$(tail -n +"$((from + 1))" "$FIGARO_MARKS" | grep -c -- "$pat")" -gt 0 ] && return 0
    sleep 0.25
  done
  return 1
}

marks_lines() { wc -l < "$FIGARO_MARKS"; }

hop_to() {
  local label="$1" id="$2" from
  from="$(marks_lines)"
  echo "{\"m\":\"harness.start\",\"label\":\"$label\",\"to\":\"$id\",\"t\":$(now_ns)}" >> "$FIGARO_MARKS"
  dp_text ":attend $id"
  dp_key Enter
  wait_mark "\"m\":\"hop\".*\"to\":\"$id" "$from" || echo "no hop mark for $label $id" >&2
  dp_stable
  echo "{\"m\":\"harness.settled\",\"label\":\"$label\",\"to\":\"$id\",\"t\":$(now_ns)}" >> "$FIGARO_MARKS"
}

shell_attend() {
  local label="$1" id="$2" from t0 t1
  from="$(marks_lines)"
  t0="$(now_ns)"
  dp_fig attend "$id" >/dev/null 2>&1
  t1="$(now_ns)"
  echo "{\"m\":\"harness.shell\",\"label\":\"$label\",\"to\":\"$id\",\"t\":$t0,\"wall_ms\":$(python3 -c "print(round(($t1 - $t0) / 1e6, 1))")}" >> "$FIGARO_MARKS"
}

profile_daemon() {
  local secs="$1" out="$2"
  curl -s --unix-socket "$DP_DIR/run/pprof.sock" "http://pprof/debug/pprof/profile?seconds=$secs" -o "$out" >/dev/null 2>&1 &
  PROF_PID=$!
}

group() {
  local name="$1" pass="$2"; shift 2
  restart_daemon
  local base; base="$(dp_new)"
  dp_pane 160 50 "$name$pass" || return 1
  dp_run "figaro listen $base"
  dp_stable
  [ "$name" = long ] && profile_daemon 20 "$OUT/cpu-$name-$pass.pprof"
  local id
  for id in "$@"; do
    hop_to "$name.$pass.cold" "$id"
    hop_to "$name.$pass.back" "$base"
    hop_to "$name.$pass.warm" "$id"
    hop_to "$name.$pass.back" "$base"
  done
  dp_tmux kill-session -t "$DP_SESS" 2>/dev/null
  for id in "$@"; do
    restart_daemon
    shell_attend "$name.$pass.shell-cold" "$id"
    shell_attend "$name.$pass.shell-warm" "$id"
  done
}

ids_of() { python3 -c "import json,sys;print(' '.join(x['id'] for x in json.load(open('$OUT/targets.json'))['$1']))"; }

main() {
  setup || return 1
  assert_isolated || return 1
  echo "load before: $(load)"
  pick
  local g
  local pass
  for pass in p1 p2; do
    for g in ${GROUPS_TO_RUN:-holders long deep}; do
      echo "load $g $pass: $(load)"
      group "$g" "$pass" $(ids_of "$g")
    done
  done
  echo "load after: $(load)"
  python3 scripts/attend-latency-report.py "$FIGARO_MARKS" "$OUT/targets.json" | tee "$OUT/report.txt"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  trap dp_down EXIT
  main "$@"
fi
