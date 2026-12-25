package ship

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/authority"
	"spaceport/internal/domain"
	"spaceport/internal/station"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type world struct {
	pilot   *Pilot
	spans   *tracetest.InMemoryExporter
	station *station.Server
	stop    func()
}

func newWorld(t *testing.T, ttl time.Duration) *world {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	st := domain.Station{ID: "pin", Name: "Pin", Kind: "station", Alliance: "helion", ClearanceTTL: ttl, PassengerCapacity: 10, CargoCapacityT: 100,
		Bays: []domain.Bay{{ID: "P1", MaxLengthM: 50, MaxMassT: 500, Collars: []string{"ring"}, HazmatRating: 1}}}
	ss, err := station.NewServer(st, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	sts := httptest.NewServer(ss.Handler())
	t.Cleanup(sts.Close)
	st.URL = sts.URL
	u := &domain.Universe{Stations: []domain.Station{st}}
	as, err := authority.NewServer(u, api.NewClient(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ats := httptest.NewServer(as.Handler())
	t.Cleanup(ats.Close)
	return &world{spans: exp, station: ss, stop: sts.Close, pilot: &Pilot{
		Ship:     domain.Ship{ID: "s", Name: "S", Class: "courier", Alliance: "helion", LengthM: 40, DryMassT: 90, Collar: "ring", NavFirmware: "4.1.3"},
		Universe: u, AuthorityURL: ats.URL, Client: api.NewClient(time.Second), Sleep: Sleep}}
}

func plan() Plan {
	return Plan{StationID: "pin", Attempt: 1, Approach: time.Millisecond,
		Manifest: domain.Manifest{VoyageID: "v1", CargoType: "ore", CargoMassT: 5, Passengers: 1}}
}

func (w *world) find(t *testing.T, name string, kind trace.SpanKind) tracetest.SpanStub {
	t.Helper()
	for range 200 { // server spans end just after the client sees the response
		for _, s := range w.spans.GetSpans() {
			if s.Name == name && s.SpanKind == kind {
				return s
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, s := range w.spans.GetSpans() {
		t.Logf("have %s %q", s.SpanKind, s.Name)
	}
	t.Fatalf("no %s span named %q", kind, name)
	return tracetest.SpanStub{}
}

func attr(s tracetest.SpanStub, key string) any {
	for _, kv := range s.Attributes {
		if kv.Key == attribute.Key(key) {
			return kv.Value.AsInterface()
		}
	}
	return nil
}

func want(t *testing.T, s tracetest.SpanStub, kv map[string]any) {
	t.Helper()
	for k, v := range kv {
		if got := attr(s, k); got != v {
			t.Errorf("%s: %s = %v (%T), want %v", s.Name, k, got, got, v)
		}
	}
}

func TestLandingIsOneWideTraceAcrossThreeServices(t *testing.T) {
	w := newWorld(t, time.Minute)
	res := w.pilot.Dock(t.Context(), plan())
	if res.Outcome != OutcomeLanded {
		t.Fatalf("got %+v", res)
	}
	dock := w.find(t, "dock", trace.SpanKindInternal)
	auth := w.find(t, "POST /clearances", trace.SpanKindServer)
	grant := w.find(t, "POST /reservations", trace.SpanKindServer)
	land := w.find(t, "POST /reservations/{id}/landing", trace.SpanKindServer)
	client := w.find(t, "POST /reservations/{id}/landing", trace.SpanKindClient)
	for _, s := range []tracetest.SpanStub{auth, grant, land, client} {
		if s.SpanContext.TraceID() != dock.SpanContext.TraceID() {
			t.Errorf("%s is in another trace", s.Name)
		}
	}
	for _, s := range []tracetest.SpanStub{dock, auth, grant, land} {
		want(t, s, map[string]any{
			"spaceport.voyage.id": "v1", "spaceport.clearance.id": res.Clearance.ClearanceID,
			"spaceport.ship.nav_firmware": "4.1.3", "spaceport.manifest.cargo.type": "ore",
			"spaceport.station.id": "pin", "spaceport.bay.id": "P1",
		})
		if s.Status.Code == codes.Error {
			t.Errorf("%s is marked as an error", s.Name)
		}
	}
	want(t, dock, map[string]any{"spaceport.outcome": "landed"})
	want(t, land, map[string]any{"http.route": "/reservations/{id}/landing", "http.request.method": "POST", "spaceport.landing.result": "landed"})
	want(t, client, map[string]any{"url.template": "/reservations/{id}/landing"})
	for _, s := range []tracetest.SpanStub{auth, grant} {
		want(t, s, map[string]any{"spaceport.clearance.decision": "granted", "spaceport.check.length.passed": true,
			"spaceport.check.length.required": 40.0, "spaceport.check.length.limit": 50.0, "spaceport.check.bay.limit": 1.0})
	}
	want(t, grant, map[string]any{"spaceport.station.bays.free": int64(1)})
}

func TestAllianceDenialNeverReachesTheStation(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.pilot.Ship.Alliance = domain.Neutral
	if res := w.pilot.Dock(t.Context(), plan()); res.Outcome != OutcomeDenied || res.Retryable {
		t.Fatalf("got %+v", res)
	}
	dock := w.find(t, "dock", trace.SpanKindInternal)
	want(t, dock, map[string]any{"spaceport.outcome": "denied", "spaceport.clearance.denial.reason": "alliance_mismatch"})
	for _, s := range w.spans.GetSpans() {
		if s.Status.Code == codes.Error {
			t.Errorf("%s: a denial is not an error", s.Name)
		}
		if s.Name == "POST /reservations" {
			t.Error("the station was called")
		}
	}
}

func TestExpiryIsLinkedToTheGrant(t *testing.T) {
	w := newWorld(t, 20*time.Millisecond)
	p := plan()
	p.Approach = 60 * time.Millisecond
	res := w.pilot.Dock(t.Context(), p)
	if res.Outcome != OutcomeExpired || !res.Retryable {
		t.Fatalf("got %+v", res)
	}
	grant := w.find(t, "POST /reservations", trace.SpanKindServer)
	exp := w.find(t, "expire reservation", trace.SpanKindInternal)
	if len(exp.Links) != 1 || exp.Links[0].SpanContext.SpanID() != grant.SpanContext.SpanID() {
		t.Errorf("links: %+v", exp.Links)
	}
	if exp.SpanContext.TraceID() == grant.SpanContext.TraceID() {
		t.Error("expiry should be its own trace")
	}
	want(t, exp, map[string]any{"spaceport.voyage.id": "v1", "spaceport.clearance.id": res.Clearance.ClearanceID})
	if dock := w.find(t, "dock", trace.SpanKindInternal); dock.Status.Code == codes.Error {
		t.Error("an expired clearance is an outcome, not a fault")
	}
	p.Previous, p.Attempt, p.Approach = res.Span, 2, time.Millisecond
	w.spans.Reset()
	w.pilot.Dock(t.Context(), p)
	if d := w.find(t, "dock", trace.SpanKindInternal); len(d.Links) != 1 || d.Links[0].SpanContext.TraceID() != res.Span.TraceID() {
		t.Errorf("a retry should link to the previous attempt: %+v", d.Links)
	}
}

func TestWrongBayIsRefused(t *testing.T) {
	w := newWorld(t, time.Minute)
	p := plan()
	p.BayID = "P9"
	if res := w.pilot.Dock(t.Context(), p); res.Outcome != OutcomeRefused {
		t.Fatalf("got %+v", res)
	}
	want(t, w.find(t, "POST /reservations/{id}/landing", trace.SpanKindServer),
		map[string]any{"spaceport.landing.result": "wrong_bay", "spaceport.bay.requested_id": "P9", "spaceport.bay.id": "P1"})
}

func TestUnreachableStationIsAnError(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.stop()
	if res := w.pilot.Dock(t.Context(), plan()); res.Outcome != OutcomeFailed {
		t.Fatalf("got %+v", res)
	}
	for _, s := range []tracetest.SpanStub{w.find(t, "dock", trace.SpanKindInternal), w.find(t, "POST /clearances", trace.SpanKindServer)} {
		want(t, s, map[string]any{"error.type": "station_unreachable"})
		if s.Status.Code != codes.Error {
			t.Errorf("%s should be an error", s.Name)
		}
	}
}

func TestStayFreesTheBayEvenWhenCancelled(t *testing.T) {
	w := newWorld(t, time.Minute)
	p := plan()
	res := w.pilot.Dock(t.Context(), p)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.pilot.Stay(ctx, res, p.Manifest, time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(w.station.Ledger.Availability().FreeBays) != 1 {
		t.Error("bay still held")
	}
	d := w.find(t, "depart", trace.SpanKindInternal)
	if len(d.Links) != 1 || d.Links[0].SpanContext.TraceID() != res.Span.TraceID() {
		t.Errorf("links: %+v", d.Links)
	}
}

func TestSlowApproachNeedsBothFactors(t *testing.T) {
	tm := domain.Timings{Approach: domain.Range{Min: 1, Max: 2}, SlowApproach: domain.Range{Min: 100, Max: 200}}
	for _, c := range []struct {
		fw, cargo string
		slow      bool
	}{{"4.2.0", "cryogenics", true}, {"4.2.0", "ore", false}, {"4.1.3", "cryogenics", false}} {
		d, _ := navigate(domain.Ship{NavFirmware: c.fw}, domain.Manifest{CargoType: c.cargo}, tm)
		if (d >= 100) != c.slow {
			t.Errorf("%s + %s took %v", c.fw, c.cargo, d)
		}
	}
}

// The planted fault must not be explained equally well by a ship's class, its collar or a hazard class.
func TestPlantedFaultIsNotConfounded(t *testing.T) {
	u, err := domain.LoadUniverse("../../config/universe.yaml", 1)
	if err != nil {
		t.Fatal(err)
	}
	classes, collars := map[string]bool{}, map[string]bool{}
	healthyClass, healthyCollar := false, false
	for _, s := range u.Ships {
		if !s.ScenarioOnly && s.NavFirmware == "4.2.0" {
			classes[s.Class], collars[s.Collar] = true, true
		}
	}
	for _, s := range u.Ships {
		if !s.ScenarioOnly && s.NavFirmware != "4.2.0" {
			healthyClass = healthyClass || classes[s.Class]
			healthyCollar = healthyCollar || collars[s.Collar]
		}
	}
	if len(classes) < 2 || len(collars) < 2 || !healthyClass || !healthyCollar {
		t.Errorf("firmware 4.2.0 tracks class %v or collar %v", classes, collars)
	}
	hazard := map[int]map[string]bool{}
	cryo := -1
	for _, c := range cargoTypes {
		if hazard[c.hazard] == nil {
			hazard[c.hazard] = map[string]bool{}
		}
		hazard[c.hazard][c.name] = true
		if c.name == "cryogenics" {
			cryo = c.hazard
		}
	}
	if len(hazard[cryo]) < 2 {
		t.Error("cryogenics is the only cargo in its hazard class")
	}
}
