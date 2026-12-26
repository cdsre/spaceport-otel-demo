# shellcheck shell=bash disable=SC2154
# Maydays, turnarounds, storms, charters and losing traffic control. Sourced by scripts/e2e.sh, with its queries in conditions.jq.
map=http://localhost:$MAP_PORT
order='{"callsign":"E2E Express","class":"courier","alliance":"neutral","firmware":"4.1.3","station_id":"anchorage","cargo_type":"ore","cargo_mass_t":10,"passengers":2}'
flight=$(curl -fsS -d "$order" "$map/api/flights" | jq -r .order_id)

scripts/scenario.sh mayday
scripts/scenario.sh turnaround
control weather storm
scripts/scenario.sh storm

for _ in $(seq 60); do
  result=$(curl -fsS "$map/api/flights/$flight")
  [[ $(jq -r .state <<<"$result") == "done" ]] && break
  sleep 0.5
done
flight_trace=$(jq -r .trace_id <<<"$result")
ships=$(curl -fsS "$map/api/state" | jq '.ships | length')

wait_for "landed_after_resending and repeats_recognised"

"${dc[@]}" --progress quiet stop traffic-control
stopped=$(date +%s)
wait_for "still_landing_since($stopped)"

check "mayday: the two ships' traces link both ways" mayday_links_both_ways
check "turnaround: customs and refuelling are in one trace" turnaround_is_one_trace
check "storm: ships land despite resending" landed_after_resending
check "storm: stations recognise repeats" repeats_recognised
check "storm: no clearance is granted twice" no_clearance_granted_twice
check "charter: denied for its alliance, and the map has its trace" "charter_denied_for_alliance(\"$flight_trace\")"
check "the map sees the whole fleet ($ships ships)" "$ships >= 11"
check "ships keep flying without traffic control" "still_landing_since($stopped)"
check "conditions clear when traffic control is gone" "clear_skies_since($((stopped + 6)))"
