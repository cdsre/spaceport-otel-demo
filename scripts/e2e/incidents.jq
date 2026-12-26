include "lib";

# Landings that began long enough after $started to be flown under the incidents.
def landings($started):
  fleet | served("POST /reservations/{id}/landing") | since($started + 8)
  | map(
      select(attr("bay.measured_mass_t") != null)
      | {
          ship: attr("ship.id"),
          bay: attr("bay.id"),
          mass: attr("bay.measured_mass_t"),
          clamp: attr("bay.clamp.duration_s"),
          excess: (attr("bay.mass_discrepancy_t") / attr("manifest.gross_mass_t"))
        }
    );

def in_worn_bay: .bay == "T2";
def is_heavy: .mass > 700;
def heavy_in_worn_bay: map(select(in_worn_bay and is_heavy));
def light_in_worn_bay: map(select(in_worn_bay and (is_heavy | not)));

def blocked_by($loiterer):
  fleet | served("POST /reservations")
  | map(select(
      attr("station.id") == "kestrel"
      and attr("clearance.denial.reason") == "station_full"
      and attr("station.longest_stay.ship_id") == $loiterer
    ));

def fixed_cryogenics_docks:
  fleet | named("dock")
  | map(select(attr("ship.nav_firmware") == "4.2.1" and attr("manifest.cargo.type") == "cryogenics") | attr("docking.status"));

def enough($started; $smuggler; $loiterer):
  (landings($started) | any(.[]; .ship == $smuggler) and heavy_in_worn_bay != [] and light_in_worn_bay != [])
  and blocked_by($loiterer) != []
  and (fixed_cryogenics_docks | index("landed") != null);

def only_smuggler_is_overweight($started; $smuggler):
  landings($started)
  | (map(select(.excess > 0.1) | .ship) | unique) == [$smuggler]
    and all(.[] | select(.ship != $smuggler); .excess | fabs < 0.01);

def only_heavy_ships_in_worn_bay_are_slow($started):
  landings($started)
  | (heavy_in_worn_bay | each(.clamp > 0.3))
    and light_in_worn_bay != []
    and all(.[] | select(.clamp > 0.3); in_worn_bay and is_heavy);

def denials_name_the_loiterer($loiterer): blocked_by($loiterer) | each(attr("ship.id") != $loiterer);

def fixed_firmware_never_expires:
  fixed_cryogenics_docks | index("landed") != null and index("expired") == null;

# Only first attempts count, because retries keep the firmware their voyage began with.
def one_ship_left_behind($started):
  fleet | named("dock") | since($started + 8)
  | map(select(attr("attempt.number") == "1" and attr("ship.nav_firmware") == "4.2.0") | .instance) | unique - ["salt-comet"] == [];

def nothing_names_an_incident: [.. | strings | select(test("incident|smuggl|loiter"; "i"))] == [];
