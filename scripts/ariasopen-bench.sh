#!/usr/bin/env bash
# ariasopen-bench.sh: time opening @arias on stores where most conversations
# are reaped (1,250 live of 6,500 and of 16,500), into one benchstat file.
#
#   scripts/ariasopen-bench.sh before.txt
#   scripts/ariasopen-bench.sh after.txt
#   benchstat before.txt after.txt
#
# Knobs: COUNT (default 3), BENCHTIME (default 5x).

set -euo pipefail
out=${1:?usage: ariasopen-bench.sh <out.txt>}
cd "$(dirname "$0")/.."
env -u FIGARO_ARIA -u FIGARO_NO_BIND go test ./internal/angelus -run '^$' \
	-bench 'BenchmarkAriasOpen' -benchtime "${BENCHTIME:-5x}" -count "${COUNT:-3}" -timeout 60m | tee "$out"
