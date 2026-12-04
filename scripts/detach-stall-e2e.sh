#!/usr/bin/env bash
set -uo pipefail
UNIT=${1:?unit}; REPO=${2:?repo}; OUT=${3:?out}; STORE=${4:?store}
ROUNDS=${ROUNDS:-400}; DISTINCT=${DISTINCT:-10}; SLOW_MS=${SLOW_MS:-2500}; BIRTH_EVERY=${BIRTH_EVERY:-0.5}
unset FIGARO_NO_SELF_SPAWN FIGARO_ARIA FIGARO_NO_BIND FIGARO_RUNTIME_DIR
mkdir -p "$OUT"; OUT=$(cd "$OUT" && pwd); cd "$REPO" || exit 2
source "$REPO/scripts/devpane.sh"
dp_init "$UNIT" || exit 2
case "$DP_DIR/run" in /var/tmp/devpane-*/run) : ;; *) echo "not a devpane dir" >&2; exit 2 ;; esac
rm -rf "$DP_DIR/state/arias"; cp -a --reflink=auto "$STORE" "$DP_DIR/state/arias" || { dp_down; exit 2; }
[ -f "$HOME/.config/figaro/policy.toml" ] && cp "$HOME/.config/figaro/policy.toml" "$DP_DIR/config/policy.toml"
DPENV=(); while IFS= read -r v; do DPENV+=("$v"); done < <(dp_env)
case " ${DPENV[*]} " in *" FIGARO_RUNTIME_DIR=$DP_DIR/run "*) : ;; *) echo "env does not name the devpane dir" >&2; dp_down; exit 2 ;; esac
[ "$DP_DIR/run" != "/run/user/$(id -u)/figaro" ] || { echo "devpane runtime is the real one" >&2; dp_down; exit 2; }
load() { awk '{print $1}' /proc/loadavg; }
now_ns() { date +%s%N; }
nodes() { ls "$DP_DIR/state/arias/ir" 2>/dev/null | wc -l; }
echo "nodes before $(nodes)" > "$OUT/$UNIT-nodes.txt"
export FIGARO_MARKS="$OUT/$UNIT-daemon.jsonl" FIGARO_PPROF=1
: > "$FIGARO_MARKS"
ARIA=$(dp_new); unset FIGARO_MARKS FIGARO_PPROF
[ -n "$ARIA" ] || { echo "no aria" >&2; dp_down; exit 2; }
dp_fig doctor pprof on > "$OUT/$UNIT-pprof-on.txt" 2>&1; PPSOCK="$DP_DIR/state/pprof.sock"
echo "daemon up, load $(load), nodes $(nodes)"
FIGS=()
for i in $(seq "$DISTINCT"); do
  id=$(dp_new); verbs='"read:*"'
  for k in 0 1 2 3; do [ $(( i & (1 << k) )) -ne 0 ] && verbs="$verbs,\"$(echo send fork set kill | cut -d' ' -f$((k + 1))):*\""; done
  dp_fig state set --id "$id" system.scopes "[$verbs]" >/dev/null 2>&1; FIGS+=("$id")
done
: > "$OUT/$UNIT-births.txt"
( while :; do s=$(now_ns); dp_fig fork "$ARIA" --stay -j >/dev/null 2>&1; e=$(now_ns); echo "$(( (e - s) / 1000000 ))" >> "$OUT/$UNIT-births.txt"; sleep "$BIRTH_EVERY"; done ) &
BIRTHS=$!
: > "$OUT/$UNIT-reads.txt"
for r in $(seq "$ROUNDS"); do
  t0=$(now_ns); pids=()
  for id in "${FIGS[@]}"; do
    ( s=$(now_ns); env -u FIGARO_NO_BIND "${DPENV[@]}" FIGARO_ARIA="$id" "$DP_FIG" state show --id @arias -j 2>/dev/null | wc -c >/dev/null; e=$(now_ns); echo "$(( (e - s) / 1000000 ))" >> "$OUT/$UNIT-reads.txt" ) &
    pids+=($!)
  done
  ( sleep "$(awk "BEGIN{print $SLOW_MS/1000}")"; for p in "${pids[@]}"; do kill -0 "$p" 2>/dev/null && { curl -s --unix-socket "$PPSOCK" "http://x/debug/pprof/goroutine?debug=2" > "$OUT/$UNIT-r$r-goroutines.txt"; echo "round $r slow at load $(load)" >> "$OUT/$UNIT-slow.txt"; break; }; done ) &
  wd=$!
  wait "${pids[@]}"; kill "$wd" 2>/dev/null; wait "$wd" 2>/dev/null
  t1=$(now_ns); echo "$r $(( (t1 - t0) / 1000000 )) load $(load)" >> "$OUT/$UNIT-rounds.txt"; sleep "${PAUSE:-0.15}"
done
kill "$BIRTHS" 2>/dev/null; wait "$BIRTHS" 2>/dev/null
echo "nodes after $(nodes)" >> "$OUT/$UNIT-nodes.txt"
python3 - "$OUT" "$UNIT" <<'EOF'
import sys
out, unit = sys.argv[1], sys.argv[2]
def stats(name):
    v = sorted(int(x) for x in open(f"{out}/{unit}-{name}.txt") if x.strip())
    if not v:
        return f"{name}: none"
    q = lambda p: v[min(len(v) - 1, int(p * len(v)))]
    return f"{name}: n={len(v)} p50={q(.5)} p95={q(.95)} p99={q(.99)} max={v[-1]} over1s={sum(x > 1000 for x in v)}"
loads = [float(l.split()[3]) for l in open(f"{out}/{unit}-rounds.txt")]
with open(f"{out}/{unit}-summary.txt", "w") as f:
    for line in (stats("reads"), stats("births"), f"load min={min(loads)} max={max(loads)}", open(f"{out}/{unit}-nodes.txt").read().strip()):
        print(line); f.write(line + "\n")
EOF
dp_down
