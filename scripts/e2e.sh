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
export ASPIRE_UI_PORT=$((base + 1)) AUTHORITY_PORT=$((base + 2)) PINHOLE_PORT=$((base + 3)) MAP_PORT=$((base + 4))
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

# Flattens OTLP JSON into one object per span. A partly written last line is skipped.
spans() {
  jq -cR 'fromjson? | .resourceSpans[]? | (.resource.attributes | map({key, value: (.value | to_entries[0].value)}) | from_entries) as $r
    | .scopeSpans[].spans[]
    | {name, kind, trace: .traceId, id: .spanId, status: (.status.code // 0), message: (.status.message // ""), dropped: (.droppedAttributesCount // 0),
       links: [.links[]?.spanId], linkTraces: [.links[]?.traceId], start: (.startTimeUnixNano | tonumber / 1e9),
       service: $r["service.name"], instance: $r["service.instance.id"], resource: $r,
       a: ((.attributes // []) | map({key, value: (.value | to_entries[0].value)}) | from_entries)}' "$out" | jq -s . >"$dir/spans.json"
}
query() { jq -e "$1" "$dir/spans.json" >/dev/null; }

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
check() {
  if query "$2"; then say "ok    $1"; else say "FAIL  $1"; failures=$((failures + 1)); fi
}
dock() { echo "[.[] | select(.name == \"dock\" and .instance == \"$1\" and .a[\"spacedemo.docking.status\"] == \"$2\")]"; }
fleet='[.[] | select(.instance | test("^(test|charter)-") | not)]'

"${dc[@]}" --progress quiet --profile fleet up -d --wait
# shellcheck source=/dev/null
source "scripts/e2e/$suite.sh"

check "no span lost attributes" 'all(.[]; .dropped == 0)'
[[ $failures == 0 ]] || { say "$failures check(s) failed; spans are in $dir/spans.json"; exit 1; }
say "passed in ${SECONDS}s"
