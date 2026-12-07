#!/usr/bin/env bash
set -uo pipefail

usage() {
  cat >&2 <<'EOF'
config-layers-bench.sh <figaro-binary> <tag> <outdir> [runs] [layout]

Times config loading on an isolated daemon over a synthetic config dir:
daemon cold start (the first CLI call spawns it), a warm CLI call (ls -j),
a CLI call that only loads config (keys path), and a configure refresh
(state outfit --refresh). layout is "flat" (everything in FIGARO_CONFIG_DIR)
or "layered" (the same files split into two FIGARO_CONFIG_BASE entries and a
small overlay). One JSON line per sample goes to <outdir>/<tag>.jsonl, load
first. Run it under flock /tmp/figaro-bench.lock.
EOF
  exit 2
}

BIN="${1:-}"; TAG="${2:-}"; OUT="${3:-}"; RUNS="${4:-7}"; LAYOUT="${5:-flat}"
[ -x "$BIN" ] && [ -n "$TAG" ] && [ -n "$OUT" ] || usage
mkdir -p "$OUT" || exit 1
OUT="$(cd "$OUT" && pwd)"
BIN="$(cd "$(dirname "$BIN")" && pwd)/$(basename "$BIN")"
D="/var/tmp/clbench-$TAG"
rm -rf "$D"
mkdir -p -m 700 "$D"/{state,run,cache,hush,config,base1,base2}

case "$D/run" in /run/user/*) echo "bench: refusing a real runtime dir" >&2; exit 1 ;; esac

fixture() {
  local dir="$1"
  mkdir -p "$dir"/{outfits,providers,skills}
  cat > "$dir/config.toml" <<'EOF'
default_outfit = "bench"

[cli]
echo_prompt = true
status_line = true

[store]
segment_size = 2097152

[telemetry]
level = "warn"
EOF
  printf 'A bench agent. Answer plainly.\n' > "$dir/credo.md"
  printf 'base_url = "http://127.0.0.1:9/v1"\n' > "$dir/providers/gateway.toml"
  local i
  for i in $(seq 1 40); do
    printf '[system]\nmodel = "auto"\nprovider = "gateway"\n\n[skills.s%d]\nfilePath = "x"\n' "$i" > "$dir/outfits/o$i.toml"
  done
  printf '[system]\nmodel = "auto"\nprovider = "gateway"\n' > "$dir/outfits/bench.toml"
  for i in $(seq 1 30); do
    mkdir -p "$dir/skills/k$i"
    printf -- '---\nname: k%d\ndescription: bench skill %d\n---\nbody\n' "$i" "$i" > "$dir/skills/k$i/SKILL.md"
  done
}

BASEVAR=""
case "$LAYOUT" in
  flat) fixture "$D/config" ;;
  layered)
    fixture "$D/base1"
    mkdir -p "$D/base2/outfits"
    mv "$D/base1/outfits/o3"?.toml "$D/base2/outfits/" 2>/dev/null
    printf '[cli]\nstatus_line = false\n' > "$D/base2/config.toml"
    printf '[cli]\necho_prompt = false\n' > "$D/config/config.toml"
    BASEVAR="FIGARO_CONFIG_BASE=$D/base1:$D/base2"
    ;;
  *) usage ;;
esac

PASS="$(head -c 24 /dev/urandom | base64 | tr -d '\n')"
fig() {
  env -u FIGARO_ARIA -u FIGARO_NO_BIND -u FIGARO_NO_SELF_SPAWN -u FIGARO_CONFIG_BASE \
    FIGARO_STATE_DIR="$D/state" FIGARO_RUNTIME_DIR="$D/run" FIGARO_CONFIG_DIR="$D/config" \
    FIGARO_CACHE_DIR="$D/cache" FIGARO_HUSH_APP="figaro-clbench-$TAG" FIGARO_HUSH_DIR="$D/hush" \
    FIGARO_HUSH_PASSPHRASE="$PASS" FIGARO_NO_UPDATE_CHECK=1 $BASEVAR "${BENCH_COMMAND:-$BIN}" "$@"
}

create_outfit() { BENCH_COMMAND="$CONFIGBENCH_HELPER" fig; }

ms() { date +%s%N; }
sample() {
  local kpi="$1"; shift
  local t0 t1 rc
  t0=$(ms); "$@" >/dev/null 2>"$D/last.err"; rc=$?; t1=$(ms)
  printf '{"tag":"%s","layout":"%s","kpi":"%s","ms":%s,"rc":%d,"load":"%s"}\n' "$TAG" "$LAYOUT" "$kpi" \
    "$(awk -v a="$t0" -v b="$t1" 'BEGIN{printf "%.2f",(b-a)/1e6}')" "$rc" "$(cut -d' ' -f1-3 /proc/loadavg)" >> "$OUT/$TAG.jsonl"
  [ "$rc" = 0 ] || { echo "bench: $kpi rc=$rc: $(head -c 400 "$D/last.err")" >&2; }
}

printf '{"tag":"%s","load":"%s","nproc":%s}\n' "$TAG" "$(cut -d' ' -f1-3 /proc/loadavg)" "$(nproc)" >> "$OUT/$TAG.jsonl"

for r in $(seq 1 "$RUNS"); do
  fig stop -f >/dev/null 2>&1
  sample daemon_cold fig ls -j
  for _ in 1 2 3; do sample cli_warm fig ls -j; done
  for _ in 1 2 3; do sample cli_config fig keys path; done
  for _ in 1 2 3; do sample configure_refresh fig state outfit --refresh; done
  if [ -n "${CONFIGBENCH_HELPER:-}" ]; then
    for _ in 1 2 3; do sample outfit_create create_outfit; done
  fi
done
fig stop -f >/dev/null 2>&1
printf '{"tag":"%s","load_after":"%s"}\n' "$TAG" "$(cut -d' ' -f1-3 /proc/loadavg)" >> "$OUT/$TAG.jsonl"
rm -rf "$D"
