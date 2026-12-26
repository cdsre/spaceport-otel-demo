include "lib";

# Requests that began long enough after $started to be flown under the incidents.
def requests($path; $started): fleet | served("POST " + $path) | since($started + 8);

# At this time scale a normal inspection takes 0.6-3.6 s, and a slow one at least 4.2 s.
def is_slow: .seconds > 3.9;
def is_waved_through: .seconds < 0.1;

def inspections($started):
  requests("/inspections"; $started)
  | map(
      select(attr("customs.result") != null)
      | {officer: attr("customs.inspector.id"), alliance: attr("ship.alliance"), seconds: attr("customs.inspection.duration_s")}
    );

def by_lax_officer_for_others($favoured):
  map(select(.officer == "inspector-3" and .alliance != $favoured));

def grants($started):
  requests("/clearances"; $started)
  | map(select(attr("clearance.decision") == "granted") | {ship: attr("ship.id"), repeated: attr("request.replayed")});

def lookups($started):
  requests("/reservations"; $started) | sort_by(.start)
  | map({
      station: attr("station.id"),
      seconds: attr("station.registry.lookup.duration_s"),
      entries: (attr("station.registry.entries") | tonumber)
    });

def refuellings($started):
  requests("/reservations/{id}/refuelling"; $started)
  | map(
      select(attr("refuelling.result") != null)
      | {station: attr("station.id"), hazardous: (attr("manifest.hazard_class") | tonumber >= 1), failed: is_error}
    );

def enough($started; $favoured; $leaky; $dry):
  (inspections($started)
    | any(.[]; is_slow) and any(.[]; is_waved_through) and by_lax_officer_for_others($favoured) != [])
  and (grants($started) | any(.[]; .repeated))
  and (lookups($started) | map(select(.station == $leaky)) | length >= 4)
  and (refuellings($started) | any(.[]; .failed) and any(.[]; .station == $dry and (.hazardous | not)));

def one_officer_is_slow($started; $officer):
  inspections($started)
  | (map(select(.officer == $officer)) | each(is_slow))
    and all(.[] | select(.officer != $officer); is_slow | not);

def one_officer_favours_one_alliance($started; $favoured):
  inspections($started)
  | (map(select(is_waved_through)) | each(.officer == "inspector-3" and .alliance == $favoured))
    and (by_lax_officer_for_others($favoured) | each(.seconds > 0.5));

def one_ship_repeats_itself($started; $echoer):
  grants($started) | map(select(.repeated) | .ship) | unique == [$echoer];

def one_registry_grows($started; $leaky):
  lookups($started)
  | (map(select(.station == $leaky))
      | length >= 4 and .[-1].seconds > .[0].seconds and .[-1].entries > .[0].entries and all(.[]; .seconds > 0.02))
    and all(.[] | select(.station != $leaky); .seconds < 0.02);

def pumps_fail_only_on_hazardous_cargo($started; $dry):
  refuellings($started)
  | (map(select(.failed)) | each(.station == $dry and .hazardous))
    and (map(select(.station == $dry)) | all(.[]; .hazardous == .failed) and any(.[]; .hazardous | not));

def nothing_names_an_incident: [.. | strings | select(test("incident|leak|echo|lax_"))] == [];
