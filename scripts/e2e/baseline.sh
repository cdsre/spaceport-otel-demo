# shellcheck shell=bash disable=SC2154
# The everyday fleet and the original scenarios. Sourced by scripts/e2e.sh, with its queries in baseline.jq.
pids=()
scripts/scenario.sh alliance & pids+=($!)
scripts/scenario.sh oversize & pids+=($!)
for s in landed expired wrong-bay full; do scripts/scenario.sh "$s"; done
for p in "${pids[@]}"; do wait "$p"; done
scripts/scenario.sh station-down

wait_for enough_docks

check "landed: one trace covers ship, authority and station" landed_in_one_trace
check "alliance: denied by the authority, station never called" alliance_denied_by_authority
check "oversize: every failing check is on one span" oversize_fails_every_check
check "full: second ship denied and told to retry" full_can_be_retried
check "expired: expiry span links to the grant" expiry_links_to_grant
check "wrong-bay: refused, with both bays recorded" wrong_bay_records_both
check "station-down: marked as an error" station_down_is_error
check "every dock has a status and description, and a reason unless it landed" docks_explain_themselves
check "custom attributes are all in the spacedemo namespace" custom_attributes_are_namespaced
check "docks are errors that say why, unless the ship landed" only_landed_docks_succeed
check "refused landings say why on the HTTP client span" refused_landings_say_why
check "denials are 403 or 409, and say why on the HTTP client span" denials_say_why
check "no denied request returns 200" no_denial_returns_200
check "saying no is not an error for the authority or station" denying_is_not_an_error
check "departures and turnarounds link to a dock" later_spans_link_to_dock
check "resources carry the standard attributes" resources_are_complete
check "health checks are not traced" health_checks_are_not_traced
check "planted problem: only the combination expires" only_the_combination_expires
say "$(run_jq -c fault_counts)"

for metric in http.server.request.duration spacedemo.clearance.decisions spacedemo.station.bays.occupied; do
  report "metric $metric" grep -q "\"name\":\"$metric\"" "$out"
done
report "logs carry trace IDs" grep -qE '"resourceLogs".*"traceId":"[0-9a-f].*clearance expired|"resourceLogs".*clearance expired.*"traceId":"[0-9a-f]' "$out"
old_logs_exported() { grep -q '"resourceLogs".*clamps closed' "$out"; }
report "old-style logs stay out of the telemetry" not old_logs_exported
