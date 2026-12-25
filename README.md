# Spaceport

A demo that shows why wide spans beat scattered logs. Ships ask a Port Authority for clearance to dock, then must land at their assigned bay before the clearance expires. Every ship and station is its own container, and all of them send OpenTelemetry data to an [Aspire dashboard](https://aspire.dev/dashboard/overview/).

```
ship ──POST /clearances──▶ port-authority ──POST /reservations──▶ station
ship ──POST /reservations/{id}/landing, /departure──────────────▶ station

all ──OTLP──▶ otel-collector ──▶ Aspire   (and Honeycomb, if you opt in)
```

## Quick start

You need Docker with Compose v2, [Task](https://taskfile.dev), `jq` and `curl`. Running the tests also needs Go 1.26.

```bash
task up      # build and start everything
task open    # Aspire at http://localhost:28888
task down
```

Eight ships start flying on their own. Run `task` to list everything else.

## The rules

- **Neutral** stations accept any ship. **Alliance** stations accept only their own members.
- The authority checks alliances. The station checks length, mass, docking collar, hazmat rating, passengers and cargo, then reserves the smallest free bay that fits.
- A clearance lasts 20 seconds. After that the bay is released and a late ship is refused.
- Ships retry up to 3 times when a station is full or their clearance expired. Otherwise they go elsewhere.

Only the station knows the state of a clearance once it is granted. The authority keeps none.

## Scenarios

Each one flies a single-use ship and prints its trace ID, so you can find it in Aspire.

| Command | What to look for |
|---|---|
| `task scenario:landed` | One trace across three services |
| `task scenario:alliance` | The authority denies it, so there is no station span |
| `task scenario:oversize` | Several failed checks on a single span |
| `task scenario:full` | `station_full`, with `retryable` set to true |
| `task scenario:expired` | A separate `expire reservation` trace, linked to the grant |
| `task scenario:wrong-bay` | The assigned and requested bays, side by side |
| `task scenario:station-down` | A real error, unlike the denials above |

All but `alliance` use Pinhole Outpost, a one-bay station the other ships never visit.

## Reading the telemetry

- **One span per operation, with everything on it.** The ship, manifest, station, bay, decision and every check are attributes of the request span, under `spaceport.*`.
- **Every check is recorded, pass or fail:** `spaceport.check.<name>.passed`, `.required` and `.limit`.
- **Denied is not broken.** Denials and expiries are outcomes in `spaceport.outcome`. Error status is for faults. The one exception is an HTTP client span that receives a 4xx, which OpenTelemetry conventions mark as an error.
- **Links join separate traces:** retries to the previous attempt, departures to the docking, and expiries to the grant.
- `service.name` is the role (`ship`, `station`, `port-authority`). `service.instance.id` says which one.

## Investigation: the missed landings

Some ships keep losing their clearance. Station staff blame careless pilots. Leave the fleet running for about ten minutes, then find out what is really going on.

1. Find `dock` spans where `spaceport.outcome` is `expired`.
2. Compare them with `dock` spans where it is `landed`. What differs in the approach?
3. Which attributes do the expired ones share? Look for landed ships that have some of them.

In Aspire, filter traces by attribute and compare a few by hand. In Honeycomb, query `name = dock`, group by `spaceport.outcome`, and run BubbleUp on the expired ones.

<details>
<summary>Answer</summary>

Navigation firmware `4.2.0` flies badly with `cryogenics` aboard. The approach takes 25-35 seconds and needs many course corrections, so the 20-second clearance runs out.

Neither attribute explains it alone: `4.2.0` ships land fine with other cargo, and other firmware lands fine with cryogenics. Separate log lines for "firmware loaded", "cargo aboard" and "clearance expired" would leave you to join them yourself. Here they are already on one span.

</details>

## Honeycomb (optional)

```bash
cp .env.local.example .env.local   # add your API key
task up:honeycomb
```

Use a key for a dedicated Honeycomb environment, so demo data stays away from real data. The endpoint defaults to the EU region.

## Adding a ship or station

1. Add an entry to `config/universe.yaml`.
2. Add a service to `compose.yaml`, copying a neighbour.

Set `SPACEPORT_TIME_SCALE=0.5` to run everything twice as fast.

## Checks

- `task check` builds, lints and runs the Go tests.
- `task e2e` runs the fleet and every scenario in a separate Compose project, then checks the telemetry that left the collector.
