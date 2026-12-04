#!/usr/bin/env bash
set -u
HEAD=${1:?head repo}
BASE=${2:?base repo}
STORES=${3:?dir holding s1 and s2 store copies}
OUT=${4:?out dir}
S=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/arias-open-e2e.sh
mkdir -p "$OUT"
quiet() { local i; for i in $(seq 120); do awk '$1 < 3 {exit 0} {exit 1}' /proc/loadavg && return; sleep 5; done; }
run() {
  case "$1" in *-load) : ;; *) quiet ;; esac
  echo "== $1 start $(date +%T) load $(cut -d' ' -f1 /proc/loadavg)"
  flock /tmp/figaro-bench.lock env RUNS="${RUNS:-5}" DISTINCT=10 bash "$S" "$1" "$2" "$OUT/$1" "$3" > "$OUT/$1.log" 2>&1
  echo "== $1 end $(date +%T) exit $?"
}
run head-s1 "$HEAD" "$STORES/s1"
run base-s1 "$BASE" "$STORES/s1"
run head-s2 "$HEAD" "$STORES/s2"
run base-s2 "$BASE" "$STORES/s2"
( cd "$HEAD" && while [ ! -e "$OUT/stop-load" ]; do go build -a -o /dev/null ./... >/dev/null 2>&1; done ) &
L1=$!
( cd "$BASE" && while [ ! -e "$OUT/stop-load" ]; do go test -count=1 ./internal/store/ >/dev/null 2>&1; done ) &
L2=$!
sleep 20
run head-s1-load "$HEAD" "$STORES/s1"
run base-s1-load "$BASE" "$STORES/s1"
touch "$OUT/stop-load"
kill $L1 $L2 2>/dev/null
wait $L1 $L2 2>/dev/null
echo MATRIX DONE
