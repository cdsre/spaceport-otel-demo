# shellcheck shell=bash disable=SC2154
# Incidents 1 to 3 and the firmware canary at once. Sourced by scripts/e2e.sh, with its queries in incidents.jq.
for i in 1 2 3; do control incident "$i" >/dev/null; done
control rollout canary
sleep 1
started=$(date +%s)
answers=$(control incident reveal)
smuggler=$(sed -n 's/^The audit: \([a-z-]*\) .*/\1/p' <<<"$answers")
loiterer=$(sed -n 's/^The queue: \([a-z-]*\) .*/\1/p' <<<"$answers")
say "smuggler=$smuggler loiterer=$loiterer"

wait_for "enough($started; \"$smuggler\"; \"$loiterer\")"

check "the audit: only the smuggler is heavier than declared" "only_smuggler_is_overweight($started; \"$smuggler\")"
check "the slow dock: only heavy ships in T2 are slow" "only_heavy_ships_in_worn_bay_are_slow($started)"
check "the queue: denials name the ship that will not leave" "denials_name_the_loiterer(\"$loiterer\")"
check "rollout: cryogenics lands on 4.2.1" fixed_firmware_never_expires
check "rollout: one ship stays on 4.2.0" "one_ship_left_behind($started)"
check "nothing in the telemetry names an incident" nothing_names_an_incident
