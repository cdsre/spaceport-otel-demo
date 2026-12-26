include "lib";

def landed_in_one_trace:
  . as $spans
  | docks("test-wren"; "landed")[0].trace as $trace
  | $trace != null and ($spans | in_trace($trace) | services == ["port-authority", "ship", "station"]);

def alliance_denied_by_authority:
  . as $spans
  | docks("test-finch"; "denied")[0]
  | attr("clearance.denial.reason") == "alliance_mismatch"
    and (.trace as $trace | $spans | in_trace($trace) | services | index("station") == null);

def oversize_fails_every_check:
  served("POST /reservations")
  | map(select(attr("ship.id") == "test-behemoth"))[0]
  | [attr("check.length.passed", "check.mass.passed", "check.cargo.passed")] == [false, false, false];

def full_can_be_retried:
  docks("test-wren"; "denied")[0]
  | attr("clearance.denial.reason") == "station_full" and attr("clearance.retryable") == true;

def expiry_links_to_grant:
  (docks("test-wren"; "expired")[0] | attr("clearance.id")) as $clearance
  | map(select(attr("clearance.id") == $clearance))
  | (served("POST /reservations")[0].id) as $grant
  | named("expire reservation") | length == 1 and .[0].links == [$grant];

def wrong_bay_records_both:
  map(select(.service == "station" and attr("landing.result") == "wrong_bay"))[0]
  | attr("bay.id") == "P1" and attr("bay.requested_id") == "P9";

def station_down_is_error:
  docks("test-wren"; "failed")[0] | is_error and .attributes["error.type"] == "station_unreachable";

def docks_explain_themselves:
  named("dock")
  | each(
      (attr("docking.description") // "") != ""
      and (attr("docking.status") == "landed") != (attr("docking.reason") != null)
    );

# Keys other than ours must belong to the semantic conventions the HTTP instrumentation uses.
def custom_attributes_are_namespaced:
  [.[].attributes | keys[] | select(test("^(spacedemo|http|url|server|client|network|user_agent|error)\\.") | not)] == [];

def only_landed_docks_succeed:
  named("dock")
  | each(
      if attr("docking.status") == "landed" then is_error | not
      else is_error and .message == attr("docking.description")
      end
    );

def refused_landings_say_why:
  map(select(is_client and http_status == "410")) | each(.message | startswith("Arrived"));

def denials_say_why:
  map(select(is_client and attr("docking.status") == "denied"))
  | each(
      is_error
      and (.message | startswith("Denied clearance"))
      and http_status == (if attr("docking.reason") == "alliance_mismatch" then "403" else "409" end)
    );

def no_denial_returns_200:
  map(select(attr("docking.status") == "denied" and http_status == "200")) == [];

def denying_is_not_an_error:
  map(select(is_server and is_error and attr("docking.status") == "denied")) == [];

def later_spans_link_to_dock:
  (named("dock") | map(.id)) as $docks
  | (named("depart") + named("turnaround"))
  | each(.links[0] as $link | $docks | index($link) != null);

def resources_are_complete:
  each(
    .resource
    | has("service.version") and has("container.id")
      and .["deployment.environment.name"] == "e2e" and .["service.namespace"] == "spaceport"
  );

def health_checks_are_not_traced: map(select(.attributes["url.path"] == "/healthz")) == [];

# Counts the fleet's docks by result, split by whether one or both suspect attributes are present.
def fault_counts:
  fleet | named("dock")
  | map({
      status: attr("docking.status"),
      firmware: (attr("ship.nav_firmware") == "4.2.0"),
      cryogenics: (attr("manifest.cargo.type") == "cryogenics"),
      class: attr("ship.class"),
      collar: attr("ship.collar")
    })
  | def count(f): map(select(f)) | length;
    {
      both_expired: count(.firmware and .cryogenics and .status == "expired"),
      both_landed: count(.firmware and .cryogenics and .status == "landed"),
      firmware_landed: count(.firmware and (.cryogenics | not) and .status == "landed"),
      cryogenics_landed: count(.cryogenics and (.firmware | not) and .status == "landed"),
      freighter_cryogenics_landed: count(.cryogenics and .class == "freighter" and .status == "landed"),
      universal_cryogenics_landed: count(.cryogenics and .collar == "universal" and .status == "landed"),
      other_expired: count((.firmware and .cryogenics | not) and .status == "expired")
    };

def enough_docks:
  fault_counts
  | .both_expired >= 4 and .firmware_landed >= 3 and .cryogenics_landed >= 3
    and .freighter_cryogenics_landed >= 1 and .universal_cryogenics_landed >= 1;

def only_the_combination_expires:
  enough_docks and (fault_counts | .both_landed == 0 and .other_expired == 0);
