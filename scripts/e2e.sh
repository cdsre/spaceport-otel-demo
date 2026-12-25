#!/usr/bin/env bash
# Runs the fleet and every scenario in a separate compose project, then checks what left the collector.
set -euo pipefail
cd "$(dirname "$0")/.."
export ASPIRE_UI_PORT=38888 AUTHORITY_PORT=38080 PINHOLE_PORT=38081
export SPACEPORT_TIME_SCALE=0.15 SPACEPORT_ENVIRONMENT=e2e APPROACH=300ms EXPIRED_APPROACH=2500ms HOLD=4s
export COMPOSE="docker compose -p spaceport-e2e -f compose.yaml -f compose.e2e.yaml"
read -ra dc <<<"$COMPOSE"
out=.e2e/telemetry.jsonl

cleanup() { "${dc[@]}" --progress quiet --profile fleet --profile scenario down --remove-orphans -t 8 >/dev/null 2>&1 || true; }
trap cleanup EXIT
cleanup
mkdir -p .e2e && chmod 777 .e2e && rm -f "$out" .e2e/spans.json

"${dc[@]}" --progress quiet --profile fleet up -d --wait

pids=()
scripts/scenario.sh alliance & pids+=($!)
scripts/scenario.sh oversize & pids+=($!)
for s in landed expired wrong-bay full; do scripts/scenario.sh "$s"; done
for p in "${pids[@]}"; do wait "$p"; done
scripts/scenario.sh station-down

# Flattens OTLP JSON into one object per span. A partly written last line is skipped.
spans() {
  jq -cR 'fromjson? | .resourceSpans[]? | (.resource.attributes | map({key, value: (.value | to_entries[0].value)}) | from_entries) as $r
    | .scopeSpans[].spans[]
    | {name, kind, trace: .traceId, id: .spanId, status: (.status.code // 0), links: [.links[]?.spanId],
       service: $r["service.name"], instance: $r["service.instance.id"], resource: $r,
       a: ((.attributes // []) | map({key, value: (.value | to_entries[0].value)}) | from_entries)}' "$out" | jq -s . > .e2e/spans.json
}

# Counts autonomous docks by result, split by whether one or both suspect attributes are present.
groups='[.[] | select(.name == "dock" and (.instance | startswith("test-") | not))
  | {o: .a["spaceport.outcome"], fw: (.a["spaceport.ship.nav_firmware"] == "4.2.0"), cryo: (.a["spaceport.manifest.cargo.type"] == "cryogenics"),
     class: .a["spaceport.ship.class"], collar: .a["spaceport.ship.collar"]}]
  | {both_expired: map(select(.fw and .cryo and .o == "expired")) | length,
     both_landed:  map(select(.fw and .cryo and .o == "landed")) | length,
     fw_landed:    map(select(.fw and (.cryo | not) and .o == "landed")) | length,
     cryo_landed:  map(select(.cryo and (.fw | not) and .o == "landed")) | length,
     freighter_cryo_landed: map(select(.cryo and .class == "freighter" and .o == "landed")) | length,
     universal_cryo_landed: map(select(.cryo and .collar == "universal" and .o == "landed")) | length,
     other_expired: map(select((.fw and .cryo | not) and .o == "expired")) | length}'
for _ in $(seq 45); do
  spans
  jq -e "$groups | .both_expired >= 4 and .fw_landed >= 3 and .cryo_landed >= 3 and .freighter_cryo_landed >= 1 and .universal_cryo_landed >= 1" .e2e/spans.json >/dev/null && break
  sleep 2
done

failures=0
check() {
  if jq -e "$2" .e2e/spans.json >/dev/null; then echo "ok    $1"; else echo "FAIL  $1"; failures=$((failures + 1)); fi
}
dock() { echo "[.[] | select(.name == \"dock\" and .instance == \"$1\" and .a[\"spaceport.outcome\"] == \"$2\")]"; }

echo
check "landed: one trace covers ship, authority and station" \
  "$(dock test-wren landed) as \$d | . as \$all | (\$d | length) >= 1 and ([\$all[] | select(.trace == \$d[0].trace) | .service] | unique == [\"port-authority\",\"ship\",\"station\"])"
check "alliance: denied by the authority, station never called" \
  "$(dock test-finch denied) as \$d | . as \$all | \$d[0].a[\"spaceport.clearance.denial.reason\"] == \"alliance_mismatch\" and ([\$all[] | select(.trace == \$d[0].trace and .service == \"station\")] == [])"
check "oversize: every failing check is on one span" \
  "[.[] | select(.name == \"POST /reservations\" and .kind == 2 and .a[\"spaceport.ship.id\"] == \"test-behemoth\")][0].a | .[\"spaceport.check.length.passed\"] == false and .[\"spaceport.check.mass.passed\"] == false and .[\"spaceport.check.cargo.passed\"] == false"
check "full: second ship denied and told to retry" \
  "$(dock test-wren denied)[0].a | .[\"spaceport.clearance.denial.reason\"] == \"station_full\" and .[\"spaceport.clearance.retryable\"] == true"
check "expired: expiry span links to the grant" \
  "$(dock test-wren expired)[0].a[\"spaceport.clearance.id\"] as \$c | [.[] | select(.name == \"POST /reservations\" and .kind == 2 and .a[\"spaceport.clearance.id\"] == \$c)][0].id as \$g | [.[] | select(.name == \"expire reservation\" and .a[\"spaceport.clearance.id\"] == \$c)] | length == 1 and .[0].links == [\$g]"
check "wrong-bay: refused, with both bays recorded" \
  "[.[] | select(.a[\"spaceport.landing.result\"] == \"wrong_bay\" and .service == \"station\")][0].a | .[\"spaceport.bay.id\"] == \"P1\" and .[\"spaceport.bay.requested_id\"] == \"P9\""
check "station-down: marked as an error" \
  "$(dock test-wren failed)[0] | .status == 2 and .a[\"error.type\"] == \"station_unreachable\""
check "denied and expired docks are not errors" \
  '[.[] | select(.name == "dock" and .status == 2 and (.a["spaceport.outcome"] | IN("denied", "expired")))] == []'
check "departures link to a dock" \
  '([.[] | select(.name == "dock") | .id]) as $d | [.[] | select(.name == "depart")] | length > 0 and all(.links[0] as $l | $d | index($l) != null)'
check "resources carry the standard attributes" \
  'all(.[]; .resource | has("service.version") and has("container.id") and ."deployment.environment.name" == "e2e" and ."service.namespace" == "spaceport")'
check "health checks are not traced" '[.[] | select(.a["url.path"] == "/healthz")] == []'
check "planted problem: only the combination expires" \
  "$groups | .both_expired >= 4 and .both_landed == 0 and .fw_landed >= 3 and .cryo_landed >= 3 and .freighter_cryo_landed >= 1 and .universal_cryo_landed >= 1 and .other_expired == 0"
jq -c "$groups" .e2e/spans.json

for m in http.server.request.duration spaceport.clearance.decisions spaceport.station.bays.occupied; do
  if grep -q "\"name\":\"$m\"" "$out"; then echo "ok    metric $m"; else echo "FAIL  metric $m"; failures=$((failures + 1)); fi
done
if grep '"resourceLogs"' "$out" | grep '"traceId":"[0-9a-f]' | grep -q 'clearance expired'; then
  echo "ok    logs carry trace IDs"
else
  echo "FAIL  logs carry trace IDs"; failures=$((failures + 1))
fi
[[ $failures == 0 ]] || { echo "$failures check(s) failed; spans are in .e2e/spans.json"; exit 1; }
