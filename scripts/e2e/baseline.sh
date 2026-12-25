# The everyday fleet and the original scenarios. Sourced by scripts/e2e.sh.
pids=()
scripts/scenario.sh alliance & pids+=($!)
scripts/scenario.sh oversize & pids+=($!)
for s in landed expired wrong-bay full; do scripts/scenario.sh "$s"; done
for p in "${pids[@]}"; do wait "$p"; done
scripts/scenario.sh station-down

# Counts autonomous docks by result, split by whether one or both suspect attributes are present.
groups="$fleet"' | [.[] | select(.name == "dock")
  | {o: .a["spacedemo.docking.status"], fw: (.a["spacedemo.ship.nav_firmware"] == "4.2.0"), cryo: (.a["spacedemo.manifest.cargo.type"] == "cryogenics"),
     class: .a["spacedemo.ship.class"], collar: .a["spacedemo.ship.collar"]}]
  | {both_expired: map(select(.fw and .cryo and .o == "expired")) | length,
     both_landed:  map(select(.fw and .cryo and .o == "landed")) | length,
     fw_landed:    map(select(.fw and (.cryo | not) and .o == "landed")) | length,
     cryo_landed:  map(select(.cryo and (.fw | not) and .o == "landed")) | length,
     freighter_cryo_landed: map(select(.cryo and .class == "freighter" and .o == "landed")) | length,
     universal_cryo_landed: map(select(.cryo and .collar == "universal" and .o == "landed")) | length,
     other_expired: map(select((.fw and .cryo | not) and .o == "expired")) | length}'
enough='.both_expired >= 4 and .fw_landed >= 3 and .cryo_landed >= 3 and .freighter_cryo_landed >= 1 and .universal_cryo_landed >= 1'
wait_for "$groups | $enough"

check "landed: one trace covers ship, authority and station" \
  "$(dock test-wren landed) as \$d | . as \$all | (\$d | length) >= 1 and ([\$all[] | select(.trace == \$d[0].trace) | .service] | unique == [\"port-authority\",\"ship\",\"station\"])"
check "alliance: denied by the authority, station never called" \
  "$(dock test-finch denied) as \$d | . as \$all | \$d[0].a[\"spacedemo.clearance.denial.reason\"] == \"alliance_mismatch\" and ([\$all[] | select(.trace == \$d[0].trace and .service == \"station\")] == [])"
check "oversize: every failing check is on one span" \
  "[.[] | select(.name == \"POST /reservations\" and .kind == 2 and .a[\"spacedemo.ship.id\"] == \"test-behemoth\")][0].a | .[\"spacedemo.check.length.passed\"] == false and .[\"spacedemo.check.mass.passed\"] == false and .[\"spacedemo.check.cargo.passed\"] == false"
check "full: second ship denied and told to retry" \
  "$(dock test-wren denied)[0].a | .[\"spacedemo.clearance.denial.reason\"] == \"station_full\" and .[\"spacedemo.clearance.retryable\"] == true"
check "expired: expiry span links to the grant" \
  "$(dock test-wren expired)[0].a[\"spacedemo.clearance.id\"] as \$c | [.[] | select(.name == \"POST /reservations\" and .kind == 2 and .a[\"spacedemo.clearance.id\"] == \$c)][0].id as \$g | [.[] | select(.name == \"expire reservation\" and .a[\"spacedemo.clearance.id\"] == \$c)] | length == 1 and .[0].links == [\$g]"
check "wrong-bay: refused, with both bays recorded" \
  "[.[] | select(.a[\"spacedemo.landing.result\"] == \"wrong_bay\" and .service == \"station\")][0].a | .[\"spacedemo.bay.id\"] == \"P1\" and .[\"spacedemo.bay.requested_id\"] == \"P9\""
check "station-down: marked as an error" \
  "$(dock test-wren failed)[0] | .status == 2 and .a[\"error.type\"] == \"station_unreachable\""
check "every dock has a status and description, and a reason unless it landed" \
  'all(.[] | select(.name == "dock"); (.a["spacedemo.docking.description"] // "") != "" and (.a["spacedemo.docking.status"] == "landed") != (.a | has("spacedemo.docking.reason")))'
# Keys other than ours must belong to the semantic conventions the HTTP instrumentation uses.
check "custom attributes are all in the spacedemo namespace" \
  '[.[].a | keys[] | select(test("^(spacedemo|http|url|server|client|network|user_agent|error)\\.") | not)] == []'
check "docks are errors that say why, unless the ship landed" \
  'all(.[] | select(.name == "dock"); if .a["spacedemo.docking.status"] == "landed" then .status != 2 else .status == 2 and .message == .a["spacedemo.docking.description"] end)'
check "refused landings say why on the HTTP client span" \
  '[.[] | select(.kind == 3 and .a["http.response.status_code"] == "410")] | length > 0 and all(.message | startswith("Arrived"))'
check "denials are 403 or 409, and say why on the HTTP client span" \
  '[.[] | select(.kind == 3 and .a["spacedemo.docking.status"] == "denied")] | length > 0 and all(.status == 2 and (.message | startswith("Denied clearance")) and .a["http.response.status_code"] == (if .a["spacedemo.docking.reason"] == "alliance_mismatch" then "403" else "409" end))'
check "no denied request returns 200" \
  '[.[] | select(.a["spacedemo.docking.status"] == "denied" and .a["http.response.status_code"] == "200")] == []'
check "saying no is not an error for the authority or station" \
  '[.[] | select(.kind == 2 and .status == 2 and .a["spacedemo.docking.status"] == "denied")] == []'
check "departures and turnarounds link to a dock" \
  '([.[] | select(.name == "dock") | .id]) as $d | [.[] | select(.name == "depart" or .name == "turnaround")] | length > 0 and all(.links[0] as $l | $d | index($l) != null)'
check "resources carry the standard attributes" \
  'all(.[]; .resource | has("service.version") and has("container.id") and ."deployment.environment.name" == "e2e" and ."service.namespace" == "spaceport")'
check "health checks are not traced" '[.[] | select(.a["url.path"] == "/healthz")] == []'
check "planted problem: only the combination expires" "$groups | $enough and .both_landed == 0 and .other_expired == 0"
say "$(jq -c "$groups" "$dir/spans.json")"

for m in http.server.request.duration spacedemo.clearance.decisions spacedemo.station.bays.occupied; do
  if grep -q "\"name\":\"$m\"" "$out"; then say "ok    metric $m"; else say "FAIL  metric $m"; failures=$((failures + 1)); fi
done
# awk reads to the end, because pipefail turns an early exit by grep -q into a failure.
if awk '/"resourceLogs"/ && /"traceId":"[0-9a-f]/ && /clearance expired/ {n++} END {exit !n}' "$out"; then
  say "ok    logs carry trace IDs"
else
  say "FAIL  logs carry trace IDs"; failures=$((failures + 1))
fi
if awk '/"resourceLogs"/ && /clamps closed/ {n++} END {exit !n}' "$out"; then say "FAIL  old-style logs were exported"; failures=$((failures + 1)); else say "ok    old-style logs stay out of the telemetry"; fi
