#!/usr/bin/env bash
# Fork latency per fork kind (issue #213): p50/p95 of tail, interior and form
# forks with 100 dirty neighbours, and of the parent's appends while it is
# forked. Runs on a real disk (default /var/tmp), never your daemon's store.
#   scripts/forkbench.sh [rounds] [out-file]
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ROUNDS=${1:-30}
OUT=${2:-/var/tmp/forkbench-$(git -C "$ROOT" rev-parse --short HEAD).txt}
cd "$ROOT"
env -u FIGARO_ARIA -u FIGARO_NO_BIND \
  FIGARO_FORK_HARNESS="$ROUNDS" \
  FIGARO_FORK_HARNESS_DIR="${FORKBENCH_DIR:-/var/tmp}" \
  FIGARO_FORK_HARNESS_OUT="$OUT" \
  go test ./internal/store/ -run '^TestForkLatencyHarness$' -count=1 -timeout 30m
cat "$OUT"
