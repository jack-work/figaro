#!/usr/bin/env bash
set -uo pipefail

UNIT=${1:?unit}
REPO=${2:?repo-dir}
OUT=${3:?out-dir}
STORE=${4:?stopped store copy to open}
RUNS=${RUNS:-5}
DISTINCT=${DISTINCT:-10}
PANE_W=${PANE_W:-200}
PANE_H=${PANE_H:-50}

unset FIGARO_NO_SELF_SPAWN FIGARO_ARIA FIGARO_NO_BIND
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mkdir -p "$OUT"
cd "$REPO" || exit 2
source "$HERE/devpane.sh"

dp_init "$UNIT" || exit 2
case "$DP_DIR/run" in
  /var/tmp/devpane-*/run) : ;;
  *) echo "arias-open: runtime dir $DP_DIR/run is not a devpane dir" >&2; exit 2 ;;
esac
[ "$DP_DIR/run" != /run/user/1000/figaro ] || { echo "arias-open: runtime dir is the real daemon's" >&2; exit 2; }

rm -rf "$DP_DIR/state/arias"
cp -a --reflink=auto "$STORE" "$DP_DIR/state/arias" || { dp_down; exit 2; }
[ -f "$HOME/.config/figaro/policy.toml" ] && cp "$HOME/.config/figaro/policy.toml" "$DP_DIR/config/policy.toml"

DPENV=()
while IFS= read -r v; do DPENV+=("$v"); done < <(dp_env)
case " ${DPENV[*]} " in
  *" FIGARO_RUNTIME_DIR=$DP_DIR/run "*) : ;;
  *) echo "arias-open: the read environment does not name the devpane runtime dir" >&2; dp_down; exit 2 ;;
esac

load() { awk '{print $1}' /proc/loadavg; }
now_ns() { date +%s%N; }

export FIGARO_MARKS="$OUT/$UNIT-daemon.jsonl" FIGARO_PPROF=1
: > "$FIGARO_MARKS"
ARIA=$(dp_new)
unset FIGARO_MARKS FIGARO_PPROF
[ -n "$ARIA" ] || { echo "arias-open: no aria" >&2; dp_down; exit 2; }
echo "arias-open: daemon up, pager attends $ARIA; load $(load)"

stall_dump() {
  local tag=$1
  curl -s --max-time 5 --unix-socket "$DP_DIR/run-pprof/pprof.sock" "http://pprof/debug/pprof/goroutine?debug=2" > "$OUT/$UNIT-stall-$tag.goroutines" 2>/dev/null
  cp "$OUT/$UNIT-daemon.jsonl" "$OUT/$UNIT-stall-$tag.marks.jsonl" 2>/dev/null
}

read_arias() {
  local who=$1 t0 t1 out pid i
  out=$(mktemp)
  t0=$(now_ns)
  env -u FIGARO_NO_BIND "${DPENV[@]}" FIGARO_ARIA="$who" "$DP_FIG" state show --id @arias -j > "$out" 2>/dev/null &
  pid=$!
  for i in $(seq 300); do kill -0 "$pid" 2>/dev/null || break; sleep 0.01; done
  if kill -0 "$pid" 2>/dev/null; then stall_dump "$who-$t0"; fi
  wait "$pid"
  t1=$(now_ns)
  echo "$(( (t1 - t0) / 1000 )) $(wc -c < "$out")"
  rm -f "$out"
}

dp_fig state show --id @arias -j > "$OUT/$UNIT-arias.json" 2>/dev/null
python3 - "$OUT/$UNIT-arias.json" <<'EOF'
import json, sys
d = json.load(open(sys.argv[1]))
rows = sum(1 for k in json.dumps(d).split('"id"')) - 1
print("arias-open: @arias holds about %d rows, %d bytes" % (rows, len(json.dumps(d))))
EOF

pager_run() {
  local r=$1 tag=$2
  local marks="$OUT/$UNIT-pager-$tag-$r.jsonl"
  : > "$marks"
  dp_pane "$PANE_W" "$PANE_H" "$tag$r" >/dev/null || return 1
  dp_run "exec env FIGARO_MARKS=$marks figaro listen $ARIA"
  sleep 3
  dp_stable >/dev/null 2>&1
  local l0
  l0=$(load)
  local k0 k1 i list_ms=""
  k0=$(now_ns)
  dp_key l
  for i in $(seq 500); do
    if dp_cap | grep -q ' arias ('; then
      k1=$(now_ns); list_ms=$(( (k1 - k0) / 1000 )); break
    fi
    sleep 0.005
  done
  echo "list_us ${list_ms:-none}" > "$OUT/$UNIT-pager-$tag-$r.list"
  sleep 2
  dp_stable >/dev/null 2>&1
  dp_cap > "$OUT/$UNIT-pager-$tag-$r.txt"
  dp_key q
  sleep 0.5
  dp_tmux kill-session -t "$DP_SESS" 2>/dev/null
  python3 - "$marks" "$l0" "$(load)" "$OUT/$UNIT-pager-$tag-$r.json" <<'EOF'
import json, sys
marks, l0, l1, out = sys.argv[1:5]
ms = []
for line in open(marks):
    try:
        ms.append(json.loads(line))
    except ValueError:
        pass
keys = [m for m in ms if m.get("m") == "key" and m.get("chord", "").strip('"') == "l"]
if not keys:
    json.dump({"error": "no l key mark"}, open(out, "w")); print(out, "no key"); sys.exit()
k = keys[-1]["t"]
frames = [m for m in ms if m.get("m") == "frame" and k <= m["t"] <= k + 3_000_000_000]
reads = [m for m in ms if m.get("m") in ("form.load", "key.paint") and m["t"] >= k]
rx = sum(m.get("bytes", 0) for m in ms if m.get("m") == "wire.rx" and k <= m["t"] <= k + 3_000_000_000)
res = {
    "first_frame_ms": (frames[0]["t"] - k) / 1e6 if frames else None,
    "last_frame_ms": (frames[-1]["t"] - k) / 1e6 if frames else None,
    "frames": len(frames),
    "wire_rx_bytes": rx,
    "loads": [{k2: v for k2, v in m.items() if k2 not in ("t", "seq", "pid", "proc")} for m in reads],
    "load_before": float(l0), "load_after": float(l1),
}
json.dump(res, open(out, "w"))
print(out, json.dumps(res))
EOF
}

rm -rf "$DP_DIR/cache/forms"
for r in $(seq "$RUNS"); do
  rm -rf "$DP_DIR/cache/forms"
  pager_run "$r" cold || echo "arias-open: cold run $r failed" >&2
done
for r in $(seq "$RUNS"); do
  pager_run "$r" cached || echo "arias-open: cached run $r failed" >&2
done

FIGS=()
for i in $(seq "$DISTINCT"); do
  id=$(dp_new)
  verbs='"read:*"'
  for k in 0 1 2 3; do
    [ $(( i & (1 << k) )) -ne 0 ] && verbs="$verbs,\"$(echo send fork set kill | cut -d' ' -f$((k + 1))):*\""
  done
  dp_fig state set --id "$id" system.scopes "[$verbs]" >/dev/null 2>&1
  FIGS+=("$id")
done
echo "arias-open: $DISTINCT figaros with distinct scopes: ${FIGS[*]}"

: > "$OUT/$UNIT-distinct.txt"
for r in $(seq "$RUNS"); do
  echo "round $r load $(load)" >> "$OUT/$UNIT-distinct.txt"
  for id in "${FIGS[@]}"; do
    echo "seq $id $(read_arias "$id")" >> "$OUT/$UNIT-distinct.txt"
  done
  t0=$(now_ns)
  pids=()
  for id in "${FIGS[@]}"; do read_arias "$id" > "$OUT/$UNIT-par-$r-$id.txt" & pids+=($!); done
  wait "${pids[@]}"
  t1=$(now_ns)
  echo "par-total-us $(( (t1 - t0) / 1000 ))" >> "$OUT/$UNIT-distinct.txt"
done

daemon_pid() {
  ss -xlpn 2>/dev/null | grep -F "$DP_DIR/run/" | grep -o 'pid=[0-9]*' | head -1 | cut -d= -f2
}
pid=$(daemon_pid)
echo "arias-open: daemon $pid rss $(awk '/VmRSS/{print $2}' "/proc/$pid/status" 2>/dev/null) kB" | tee "$OUT/$UNIT-rss.txt"
python3 "$HERE/arias-open-summary.py" "$OUT" "$UNIT"
echo "arias-open: load end $(load)"
dp_down
