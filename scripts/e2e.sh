#!/usr/bin/env bash
# Runs one suite in its own compose project, then checks what left the collector.
set -euo pipefail
cd "$(dirname "$0")/.."
suite=${1:-baseline}
case "$suite" in
  baseline) base=38100 ;;
  incidents) base=38200 ;;
  conditions) base=38300 ;;
  mysteries) base=38400 ;;
  *) echo "usage: $0 baseline|incidents|mysteries|conditions" >&2; exit 2 ;;
esac
export E2E_SUITE=$suite SPACEPORT_ENVIRONMENT=e2e MAP_BIND=127.0.0.1
export ASPIRE_UI_PORT=$((base + 1)) PINHOLE_PORT=$((base + 2)) MAP_PORT=$((base + 3))
export SPACEPORT_TIME_SCALE=0.15 APPROACH=300ms EXPIRED_APPROACH=2500ms HOLD=4s
[[ $suite == conditions ]] && export SPACEPORT_TIME_SCALE=0.3 VICTIM_APPROACH=2500ms
export COMPOSE="docker compose -p spaceport-e2e-$suite -f compose.yaml -f compose.e2e.yaml"
read -ra dc <<<"$COMPOSE"
dir=.e2e/$suite
out=$dir/telemetry.jsonl
log=$dir/report.txt

cleanup() { "${dc[@]}" --progress quiet --profile fleet --profile scenario down --remove-orphans -t 8 >/dev/null 2>&1 || true; }
trap cleanup EXIT
cleanup
mkdir -p "$dir" && chmod 777 "$dir" && rm -f "$out" "$dir/spans.json" && : >"$log"

say() { echo "[$suite] $*" | tee -a "$log"; }
control() { "${dc[@]}" exec -T traffic-control /spaceport control "$@"; }

not() { ! "$@"; }

# Queries are the functions in scripts/e2e/$suite.jq and lib.jq.
run_jq() { jq -L scripts/e2e "$1" "include \"lib\"; include \"$suite\"; $2" "$dir/spans.json"; }
query() { run_jq -e "$1" >/dev/null; }
spans() { jq -L scripts/e2e -cR 'include "lib"; flatten_spans' "$out" | jq -s . >"$dir/spans.json"; }

# Polls until the telemetry satisfies a condition, or gives up and lets the checks report why.
wait_for() {
  local end=$((SECONDS + 90))
  while ((SECONDS < end)); do
    spans
    query "$1" && return
    sleep 2
  done
  say "gave up waiting"
}

failures=0
# Runs a command and records whether it succeeded.
report() {
  local name=$1
  shift
  if "$@"; then say "ok    $name"; else say "FAIL  $name"; failures=$((failures + 1)); fi
}
check() { report "$1" query "$2"; }

"${dc[@]}" --progress quiet --profile fleet up -d --wait
# shellcheck source=/dev/null
source "scripts/e2e/$suite.sh"

check "no span lost attributes" no_attributes_lost
[[ $failures == 0 ]] || { say "$failures check(s) failed; spans are in $dir/spans.json"; exit 1; }
say "passed in ${SECONDS}s"
