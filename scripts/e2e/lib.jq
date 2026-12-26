# Shared by every suite. The input to each check is the array of spans that left the collector.

def plain: map({key, value: (.value | to_entries[0].value)}) | from_entries;

# Turns one line of OTLP JSON into one object per span. A partly written last line is skipped.
def flatten_spans:
  fromjson? | .resourceSpans[]?
  | (.resource.attributes | plain) as $resource
  | .scopeSpans[].spans[]
  | {
      name, kind,
      trace: .traceId,
      id: .spanId,
      status: (.status.code // 0),
      message: (.status.message // ""),
      dropped: (.droppedAttributesCount // 0),
      links: [.links[]?.spanId],
      link_traces: [.links[]?.traceId],
      start: (.startTimeUnixNano | tonumber / 1e9),
      service: $resource["service.name"],
      instance: $resource["service.instance.id"],
      resource: $resource,
      attributes: ((.attributes // []) | plain)
    };

def attr($name): .attributes["spacedemo." + $name];
def http_status: .attributes["http.response.status_code"];

def is_server: .kind == 2;
def is_client: .kind == 3;
def is_error: .status == 2;

# True when there is at least one item and all of them match.
def each(f): length > 0 and all(.[]; f);

def named($name): map(select(.name == $name));
def served($name): named($name) | map(select(is_server));
def since($time): map(select(.start > $time));
def in_trace($id): map(select(.trace == $id));
def services: map(.service) | unique;

# Ships that fly on their own, leaving out scenarios and charters.
def fleet: map(select(.instance | test("^(test|charter)-") | not));
def docks($status): named("dock") | map(select(attr("docking.status") == $status));
def docks($ship; $status): docks($status) | map(select(.instance == $ship));

def no_attributes_lost: all(.[]; .dropped == 0);
