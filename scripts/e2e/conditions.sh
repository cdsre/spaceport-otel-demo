# Maydays, turnarounds, storms, charters and losing traffic control. Sourced by scripts/e2e.sh.
map=http://localhost:$MAP_PORT
order='{"callsign":"E2E Express","class":"courier","alliance":"neutral","firmware":"4.1.3","station_id":"anchorage","cargo_type":"ore","cargo_mass_t":10,"passengers":2}'
flight=$(curl -fsS -d "$order" "$map/api/flights" | jq -r .order_id)

scripts/scenario.sh mayday
scripts/scenario.sh turnaround
control weather storm
scripts/scenario.sh storm

for _ in $(seq 60); do
  result=$(curl -fsS "$map/api/flights/$flight")
  [[ $(jq -r .state <<<"$result") == done ]] && break
  sleep 0.5
done
flight_trace=$(jq -r .trace_id <<<"$result")
ships=$(curl -fsS "$map/api/state" | jq '.ships | length')

stormy='[.[] | select(.name == "dock" and .a["spacedemo.weather"] == "storm" and .a["spacedemo.docking.status"] == "landed" and .a["spacedemo.comms.resends"] != "0")]'
replayed='[.[] | select(.kind == 2 and .a["spacedemo.request.replayed"] == true)]'
wait_for "($stormy | length >= 2) and ($replayed | length >= 1)"

"${dc[@]}" --progress quiet stop traffic-control
stopped=$(date +%s)
wait_for "$fleet | [.[] | select(.name == \"dock\" and .start > $stopped and .a[\"spacedemo.docking.status\"] == \"landed\")] | length >= 3"

check "mayday: the two ships' traces link both ways" \
  "$(dock test-finch landed)[0].trace as \$m | $(dock test-wren bumped)[0].trace as \$v | ([.[] | select(.trace == \$m) | .linkTraces[]] | index(\$v) != null) and ([.[] | select(.trace == \$v) | .linkTraces[]] | index(\$m) != null)"
check "turnaround: customs and refuelling are in one trace" \
  '[.[] | select(.name == "turnaround" and .instance == "test-wren")][0] as $t | ($t.a["spacedemo.turnaround.held_up_by"] | IN("customs", "refuelling")) and ([.[] | select(.trace == $t.trace) | .service] | unique == ["customs","ship","station"])'
check "storm: ships land despite resending" "$stormy | length >= 2"
check "storm: stations recognise repeats" "$replayed | length >= 1"
check "storm: no clearance is granted twice" \
  '[.[] | select(.name == "POST /reservations" and .kind == 2 and .a["spacedemo.clearance.decision"] == "granted" and .a["spacedemo.request.replayed"] == false) | .a["spacedemo.clearance.id"]] | length > 0 and length == (unique | length)'
check "charter: denied for its alliance, and the map has its trace" \
  "[.[] | select(.name == \"dock\" and .trace == \"$flight_trace\")][0].a | .[\"spacedemo.ship.name\"] == \"E2E Express\" and .[\"spacedemo.clearance.denial.reason\"] == \"alliance_mismatch\""
check "the map sees the whole fleet ($ships ships)" "$ships >= 11"
check "ships keep flying without traffic control" \
  "$fleet | [.[] | select(.name == \"dock\" and .start > $stopped and .a[\"spacedemo.docking.status\"] == \"landed\")] | length >= 3"
check "conditions clear when traffic control is gone" \
  "$fleet | [.[] | select(.name == \"dock\" and .start > $((stopped + 6)))] | length == 0 or all(.a[\"spacedemo.weather\"] == \"clear\")"
