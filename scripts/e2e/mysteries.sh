# Incidents 4 to 8 at once. Each shows in different attributes, so they can be told apart. Sourced by scripts/e2e.sh.
for i in 4 5 6 7 8; do control incident "$i" >/dev/null; done
sleep 1
started=$(date +%s)
answers=$(control incident reveal)
answer() { sed -n "s/^$1: $2.*/\1/p" <<<"$answers"; }
officer=$(answer "The late departures" '\([a-z0-9-]*\) takes')
echoer=$(answer "The busy switchboard" '\([a-z-]*\) has')
leaky=$(answer "The long wait" 'The clearance registry at \([a-z]*\) ')
favoured=$(answer "The contraband" 'inspector-3 waves \([a-z]*\) ')
dry=$(answer "The empty tanks" 'The fuel pumps at \([a-z]*\) ')
say "officer=$officer echoer=$echoer leaky=$leaky favoured=$favoured dry=$dry"

late=".start > $((started + 8))"
# At this time scale a normal inspection takes 0.6-3.6s, and a slow one at least 4.2s.
inspections="$fleet | [.[] | select(.name == \"POST /inspections\" and .kind == 2 and .a[\"spacedemo.customs.result\"] != null and $late)
  | {who: .a[\"spacedemo.customs.inspector.id\"], alliance: .a[\"spacedemo.ship.alliance\"], t: .a[\"spacedemo.customs.inspection.duration_s\"]}]"
granted="$fleet | [.[] | select(.name == \"POST /clearances\" and .kind == 2 and .a[\"spacedemo.clearance.decision\"] == \"granted\" and $late)
  | {ship: .a[\"spacedemo.ship.id\"], again: .a[\"spacedemo.request.replayed\"]}]"
lookups="$fleet | [.[] | select(.name == \"POST /reservations\" and .kind == 2 and $late)
  | {st: .a[\"spacedemo.station.id\"], t: .a[\"spacedemo.station.registry.lookup.duration_s\"], n: (.a[\"spacedemo.station.registry.entries\"] | tonumber), start}] | sort_by(.start)"
pumps="$fleet | [.[] | select(.name == \"POST /reservations/{id}/refuelling\" and .kind == 2 and .a[\"spacedemo.refuelling.result\"] != null and $late)
  | {st: .a[\"spacedemo.station.id\"], hazard: (.a[\"spacedemo.manifest.hazard_class\"] | tonumber), status}]"

wait_for "($inspections | any(.t > 3.9) and any(.t < 0.1) and any(.who == \"inspector-3\" and .alliance != \"$favoured\")) and ($granted | any(.again))
  and ($lookups | map(select(.st == \"$leaky\")) | length >= 4) and ($pumps | any(.status == 2) and any(.st == \"$dry\" and .hazard == 0))"

check "the late departures: one inspector is always slow, and no other is" \
  "$inspections | ([.[] | select(.who == \"$officer\")] | length >= 1 and all(.t > 3.9)) and all(.[] | select(.who != \"$officer\"); .t < 3.9)"
check "the contraband: one inspector waves through one alliance only" \
  "$inspections | ([.[] | select(.t < 0.1)] | length >= 1 and all(.who == \"inspector-3\" and .alliance == \"$favoured\")) and ([.[] | select(.who == \"inspector-3\" and .alliance != \"$favoured\")] | length >= 1 and all(.t > 0.5))"
check "the busy switchboard: only one ship repeats itself" "$granted | ([.[] | select(.again) | .ship] | unique) == [\"$echoer\"]"
check "the long wait: one station gets slower as its registry grows" \
  "$lookups | ([.[] | select(.st == \"$leaky\")] | length >= 4 and .[-1].t > .[0].t and .[-1].n > .[0].n and all(.t > 0.02)) and all(.[] | select(.st != \"$leaky\"); .t < 0.02)"
check "the empty tanks: errors need both the station and hazardous cargo" \
  "$pumps | ([.[] | select(.status == 2)] | length >= 1 and all(.st == \"$dry\" and .hazard >= 1)) and ([.[] | select(.st == \"$dry\" and .hazard >= 1)] | all(.status == 2)) and ([.[] | select(.st == \"$dry\" and .hazard == 0)] | length >= 1)"
check "nothing in the telemetry names an incident" '[.. | strings | select(test("incident|leak|echo|lax_"))] == []'
