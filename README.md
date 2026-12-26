# Spaceport

A demo that shows why wide spans beat scattered logs. Ships ask a Port Authority for clearance to dock, then must land at their assigned bay before the clearance expires. Every ship and station is its own container, and all of them send OpenTelemetry data to an [Aspire dashboard](https://aspire.dev/dashboard/overview/).

![The traffic map, with ships flying between five stations](docs/map.png)

```
ship ──POST /clearances──▶ port-authority ──POST /reservations──▶ station
ship ──POST /reservations/{id}/landing, /refuelling, /customs, /departure──▶ station
station ──POST /inspections──▶ customs

all of the above ──OTLP──▶ otel-collector ──▶ Aspire   (and Honeycomb, if you opt in)
```

## Quick start

You need Docker with Compose v2, [Task](https://taskfile.dev), `jq` and `curl`. `task check` also needs Go 1.26, [golangci-lint](https://golangci-lint.run) and [ShellCheck](https://www.shellcheck.net).

```bash
task up      # build and start everything
task map     # live traffic map at http://localhost:28082
task open    # Aspire at http://localhost:28888
task down
```

Eight ships start flying on their own. Run `task` to list everything else.

## The story: missed landings

Some ships keep losing their clearance. Station staff blame careless pilots. Leave the fleet running for about ten minutes, then work through it.

### 1. Try it with logs

Every container also prints traditional log lines. Nothing is hidden: the cause is in there.

```bash
task logs:grep -- expired
task logs:grep -- SHIP     # a ship you want to follow
```

Give it five minutes. Which ship lost its clearance? What was it carrying? What do the others have in common?

### 2. Try it with wide spans

1. Find `dock` spans where `spacedemo.docking.status` is `expired`.
2. Compare them with `dock` spans where it is `landed`. What differs in the approach?
3. Which attributes do the expired ones share? Look for landed ships that have some of them.

In Aspire, filter traces by attribute and compare a few by hand. In Honeycomb, query `name = dock`, group by `spacedemo.docking.status`, and run BubbleUp on the expired ones.

<details>
<summary>Answer</summary>

Navigation firmware `4.2.0` flies badly with `cryogenics` aboard. The approach takes 25-35 seconds and needs many course corrections, so the 20-second clearance runs out.

Neither attribute explains it alone: `4.2.0` ships land fine with other cargo, and other firmware lands fine with cryogenics. In the logs, firmware, cargo and expiry are separate lines in separate containers, so you have to join them yourself. Here they are already on one span.

</details>

### 3. Ship the fix, and prove it

```bash
task rollout:firmware   # two of the three affected ships get the fix
```

Give it another ten minutes, then compare outcomes for the old and new firmware, looking only at the cargo that caused trouble. The third ship is your control. When you are convinced, run `task rollout:all`. `task rollout:undo` puts everything back.

## More mysteries

Start one, give it a few minutes, and find the cause in the telemetry. No span or log names the fault.

Start from the complaint, not from a field you suspect:

1. **Look at everything.** Graph the count, duration and errors of the operation people complain about.
2. **Find what is odd.** It might be a second band, a steady climb, a jump in volume, or errors.
3. **Ask what is different about it.** Compare the odd spans with the rest (BubbleUp does this in Honeycomb).
4. **Test the idea.** Filter to it. If some of what is left is still normal, there is more to find, so go round again.

| Command | The complaint |
|---|---|
| `task incident:1` | **The audit.** More cargo is leaving than ever arrived |
| `task incident:2` | **The slow dock.** Landing sometimes takes seconds longer, but the average looks fine |
| `task incident:3` | **The queue.** Freeport Kestrel is turning ships away, though nothing has failed |
| `task incident:4` | **The late departures.** Turnarounds sometimes drag on. Staff blame hazardous cargo |
| `task incident:5` | **The busy switchboard.** The Port Authority is struggling to keep up, though traffic looks normal |
| `task incident:6` | **The long wait.** Ships are waiting too long for clearance. It was fine when the shift started |
| `task incident:7` | **The contraband.** Contraband is turning up, but customs cleared every ship |
| `task incident:8` | **The empty tanks.** Some ships leave without a full load of fuel |
| `task incident:random` | One of these at random. You get the complaint but not the name |

`task incident:reveal` gives the answer and `task incident:clear` ends it.

## The map

`task map` shows ships moving, bays filling and clearances counting down. Select a ship to open its latest trace in Aspire.

You can also **fly your own ship**. Choose a ship, cargo and destination, and one of three charter containers flies it. The result links to your trace.

To let a room full of people use the map, copy `.env.local.example` to `.env.local`, set `MAP_BIND=0.0.0.0` in it and run `task up`. Anyone on your network can then book flights, but the mysteries cannot be started or revealed from the map. Trace links point to `localhost`, so they only work on your machine unless you also publish Aspire and set `ASPIRE_PUBLIC_URL`. Aspire has no login here, so think before you publish it.

## Solar storms

`task weather:storm` delays every message ships send and loses about 30% of the messages or their replies. `task weather:clear` ends it.

Ships resend when no reply comes. Sometimes the station had already acted and only the reply was lost, so stations recognise repeats instead of booking a second bay. Look for `http.request.resend_count` on client spans and `spacedemo.request.replayed` on server spans.

## Scenarios

Each one flies a single-use ship and prints its trace ID. They ignore storms and incidents, so they behave the same way each time. The one thing they share with the fleet is the queue for customs.

| Command | What to look for |
|---|---|
| `task scenario:landed` | One trace across three services |
| `task scenario:alliance` | The authority denies it, so there is no station span |
| `task scenario:oversize` | Several failed checks on a single span |
| `task scenario:full` | `station_full`, with `retryable` set to true |
| `task scenario:expired` | A separate `expire reservation` trace, linked to the grant |
| `task scenario:wrong-bay` | The assigned and requested bays, side by side |
| `task scenario:mayday` | Two traces linked both ways: one ship's emergency is another's lost bay |
| `task scenario:turnaround` | Refuelling and customs in parallel, and `held_up_by` saying which was slower |
| `task scenario:storm` | Resent messages (losses are random, so run it a few times) |
| `task scenario:station-down` | The authority span is an error too, unlike the denials above |

All but `alliance` use Pinhole Outpost, a one-bay station the other ships never visit.

## The rules

- **Neutral** stations accept any ship. **Alliance** stations accept only their own members.
- The authority checks alliances. The station checks length, mass, docking collar, hazmat rating, passengers and cargo, then reserves the smallest free bay that fits.
- A clearance lasts 20 seconds, or 10 at Pinhole Outpost. After that the bay is released and a late ship is refused.
- Ships try up to 3 times when a station is full, their clearance expired or a mayday took their bay. Otherwise they go elsewhere.
- A **mayday** overrides alliances and can take a reserved bay, but never one with a ship in it.
- After landing, ships refuel and clear customs before leaving. All stations share three customs inspectors.

Only the station knows the state of a clearance once it is granted. The authority keeps none.

## Reading the telemetry

- **One span per operation, with everything on it.** The ship, manifest, station, bay, decision and every check are attributes of the request span, under `spacedemo.*`.
- **Start with `spacedemo.docking.*`.** On `dock` spans, and on the authority and station spans that made the decision, `status` says what happened (`landed`, `denied`, `expired`), `reason` is a code to group by (`station_full`, `clearance_expired`) and `description` is a sentence, such as "Arrived 11.8 s after the clearance for bay H2 expired". When a ship is turned away, the sentence is also logged on the trace.
- **Everything of ours is under `spacedemo.*`.** Any other attribute follows the OpenTelemetry conventions.
- **Every check is recorded, pass or fail:** `spacedemo.check.<name>.passed`, `.required` and `.limit`.
- **Refusals use HTTP status codes.** `403` is the wrong alliance, `409` is a station that cannot take the ship or a landing at the wrong bay, and `410` is a clearance that has expired or been bumped. The HTTP client span that receives one is an error with the reason as its message.
- **A ship that does not land is an error, with the reason as its status message.** The authority and station spans that turned it away are not errors, because saying no is their job. They are errors only when something is broken.
- **Links join separate traces:** retries to the previous attempt, turnarounds and departures to the docking, expiries to the grant, and maydays to the ship they displaced.
- `service.name` is the role (`ship`, `station`, `port-authority`, `customs`). `service.instance.id` says which one.
- **Traffic control is not instrumented.** It is stage machinery that runs the map and the mysteries. Ships keep flying without it.

## Honeycomb (optional)

```bash
cp .env.local.example .env.local   # add your API key
task up:honeycomb
```

`task restart:honeycomb` recreates the stack and keeps sending. Use a key for a dedicated Honeycomb environment, so demo data stays away from real data. The endpoint defaults to the EU region.

## Adding a ship or station

1. Add an entry to `config/universe.yaml`.
2. Add a service to `compose.yaml`, copying a neighbour.

Set `SPACEPORT_TIME_SCALE=0.5` in `.env.local` to run everything twice as fast.

## Finding your way around

| Path | What is there |
|---|---|
| `cmd/spaceport` | The one binary, which plays every role |
| `internal/domain` | The rules: who may dock, and where they fit |
| `internal/authority`, `station`, `customs`, `ship` | One package for each service |
| `internal/control` | Traffic control: the map, charters, weather and incidents |
| `internal/telemetry` | OpenTelemetry setup and every `spacedemo.*` attribute |
| `internal/api` | The messages between services, and the traced HTTP client |
| `config/universe.yaml` | Stations, ships and timings |
| `scripts` | Scenarios and end-to-end checks |

## Checks

- `task check` builds, lints and runs the Go tests.
- `task vuln` looks for known vulnerabilities.
- `task e2e` runs four suites side by side in separate Compose projects, then checks the telemetry that left the collector.

## Licence

[Apache 2.0](LICENSE)
