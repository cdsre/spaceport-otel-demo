include "lib";

def traces_link($from; $to): in_trace($from) | map(.link_traces[]) | index($to) != null;

def mayday_links_both_ways:
  (docks("test-finch"; "landed")[0].trace) as $mayday
  | (docks("test-wren"; "bumped")[0].trace) as $victim
  | traces_link($mayday; $victim) and traces_link($victim; $mayday);

def turnaround_is_one_trace:
  (named("turnaround") | map(select(.instance == "test-wren"))[0]) as $turnaround
  | ($turnaround | attr("turnaround.held_up_by") | IN("customs", "refuelling"))
    and (in_trace($turnaround.trace) | services == ["customs", "ship", "station"]);

def landed_after_resending:
  docks("landed") | map(select(attr("weather") == "storm" and attr("comms.resends") != "0")) | length >= 2;

def repeats_recognised: map(select(is_server and attr("request.replayed") == true)) | length >= 1;

def no_clearance_granted_twice:
  served("POST /reservations")
  | map(select(attr("clearance.decision") == "granted" and attr("request.replayed") == false) | attr("clearance.id"))
  | length > 0 and length == (unique | length);

def charter_denied_for_alliance($trace):
  named("dock") | in_trace($trace)[0]
  | attr("ship.name") == "E2E Express" and attr("clearance.denial.reason") == "alliance_mismatch";

def still_landing_since($stopped): fleet | docks("landed") | since($stopped) | length >= 3;

def clear_skies_since($time): fleet | named("dock") | since($time) | all(.[]; attr("weather") == "clear");
