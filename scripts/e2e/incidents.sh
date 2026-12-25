# All three incidents and the firmware canary at once. Sourced by scripts/e2e.sh.
for i in 1 2 3; do control incident "$i" >/dev/null; done
control rollout canary
sleep 1
started=$(date +%s)
answers=$(control incident reveal)
smuggler=$(sed -n 's/^The audit: \([a-z-]*\) .*/\1/p' <<<"$answers")
loiterer=$(sed -n 's/^The queue: \([a-z-]*\) .*/\1/p' <<<"$answers")
say "smuggler=$smuggler loiterer=$loiterer"

# Give voyages that began before the incidents time to finish.
landings="$fleet"' | [.[] | select(.name == "POST /reservations/{id}/landing" and .kind == 2 and .a["spacedemo.bay.measured_mass_t"] != null)
  | . + {off: (.a["spacedemo.bay.mass_discrepancy_t"] / .a["spacedemo.manifest.gross_mass_t"]), mass: .a["spacedemo.bay.measured_mass_t"],
         clamp: .a["spacedemo.bay.clamp.duration_s"], ship: .a["spacedemo.ship.id"], bay: .a["spacedemo.bay.id"]}]'
late="[.[] | select(.start > $((started + 8)))]"
heavy='select(.bay == "T2" and .mass > 700)'
light='select(.bay == "T2" and .mass <= 700)'
blocked="$fleet"' | [.[] | select(.name == "POST /reservations" and .kind == 2 and .a["spacedemo.station.id"] == "kestrel"
  and .a["spacedemo.clearance.denial.reason"] == "station_full" and .a["spacedemo.station.longest_stay.ship_id"] == "'"$loiterer"'")]'
fixed="$fleet"' | [.[] | select(.name == "dock" and .a["spacedemo.ship.nav_firmware"] == "4.2.1" and .a["spacedemo.manifest.cargo.type"] == "cryogenics") | .a["spacedemo.docking.status"]]'

wait_for "($landings | $late | ([.[] | select(.ship == \"$smuggler\")] | length >= 1) and ([.[] | $heavy] | length >= 1) and ([.[] | $light] | length >= 1))
  and ($blocked | length >= 1) and ($fixed | index(\"landed\") != null)"

check "the audit: only the smuggler is heavier than declared" \
  "$landings | $late | ([.[] | select(.off > 0.1) | .ship] | unique) == [\"$smuggler\"] and all(.[] | select(.ship != \"$smuggler\"); .off < 0.01 and .off > -0.01)"
check "the slow dock: only heavy ships in T2 are slow" \
  "$landings | $late | ([.[] | $heavy] | length >= 1 and all(.clamp > 0.3)) and ([.[] | $light] | length >= 1) and ([.[] | select(.clamp > 0.3 and (.bay != \"T2\" or .mass <= 700))] == [])"
check "the queue: denials name the ship that will not leave" \
  "$blocked | length >= 1 and all(.a[\"spacedemo.ship.id\"] != \"$loiterer\")"
check "rollout: cryogenics lands on 4.2.1" "$fixed | index(\"landed\") != null and index(\"expired\") == null"
check "rollout: one ship stays on 4.2.0" \
  "$fleet | [.[] | select(.name == \"dock\" and .start > $((started + 8)) and .a[\"spacedemo.ship.nav_firmware\"] == \"4.2.0\") | .instance] | unique - [\"salt-comet\"] == []"
check "nothing in the telemetry names an incident" '[.. | strings | select(test("incident|smuggl|loiter"; "i"))] == []'
