# shellcheck shell=bash disable=SC2154
# Incidents 4 to 8 at once. Each shows in different attributes, so they can be told apart.
# Sourced by scripts/e2e.sh, with its queries in mysteries.jq.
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

wait_for "enough($started; \"$favoured\"; \"$leaky\"; \"$dry\")"

check "the late departures: one inspector is always slow, and no other is" "one_officer_is_slow($started; \"$officer\")"
check "the contraband: one inspector waves through one alliance only" "one_officer_favours_one_alliance($started; \"$favoured\")"
check "the busy switchboard: only one ship repeats itself" "one_ship_repeats_itself($started; \"$echoer\")"
check "the long wait: one station gets slower as its registry grows" "one_registry_grows($started; \"$leaky\")"
check "the empty tanks: errors need both the station and hazardous cargo" "pumps_fail_only_on_hazardous_cargo($started; \"$dry\")"
check "nothing in the telemetry names an incident" nothing_names_an_incident
