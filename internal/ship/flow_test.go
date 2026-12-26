package ship

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/authority"
	"spaceport/internal/control"
	"spaceport/internal/customs"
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
	customs *httptest.Server

	conditions control.Directives // set between flights
}

func newWorld(t *testing.T, ttl time.Duration) *world {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	st := domain.Station{ID: "pin", Name: "Pin", Kind: "station", Alliance: "helion", ClearanceTTL: ttl, PassengerCapacity: 10, CargoCapacityT: 100,
		Bays: []domain.Bay{{ID: "P1", MaxLengthM: 50, MaxMassT: 500, Collars: []string{"ring"}, HazmatRating: 1}}}
	ss, err := station.NewServer(st, domain.Timings{MaxStay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	inspections := customs.NewServer(&domain.Universe{Inspectors: 1,
		Ships:   []domain.Ship{{ID: "scenario", ScenarioOnly: true}},
		Timings: domain.Timings{Inspection: domain.Range{Min: 30 * time.Millisecond, Max: 31 * time.Millisecond}}})
	cs := httptest.NewServer(inspections.Handler())
	t.Cleanup(cs.Close)
	ss.Customs, ss.CustomsURL = api.NewClient(time.Second, nil), cs.URL
	sts := httptest.NewServer(ss.Handler())
	t.Cleanup(sts.Close)
	st.URL = sts.URL
	u := &domain.Universe{Stations: []domain.Station{st}}
	as, err := authority.NewServer(u, api.NewClient(time.Second, nil))
	if err != nil {
		t.Fatal(err)
	}
	ats := httptest.NewServer(as.Handler())
	t.Cleanup(ats.Close)
	w := &world{spans: exp, station: ss, stop: sts.Close, customs: cs, pilot: &Pilot{
		Ship:     domain.Ship{ID: "s", Name: "S", Class: "courier", Alliance: "helion", LengthM: 40, DryMassT: 90, Collar: "ring", NavFirmware: "4.1.3"},
		Universe: u, AuthorityURL: ats.URL, Client: api.NewClient(time.Second, nil), Wired: api.NewClient(time.Second, nil), Sleep: Sleep}}
	ss.Conditions = func() control.Directives { return w.conditions }
	inspections.Conditions = ss.Conditions
	return w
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
	if res.Outcome != domain.DockingLanded {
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
			"spacedemo.voyage.id": "v1", "spacedemo.clearance.id": res.Clearance.ClearanceID,
			"spacedemo.ship.nav_firmware": "4.1.3", "spacedemo.manifest.cargo.type": "ore",
			"spacedemo.station.id": "pin", "spacedemo.bay.id": "P1",
		})
		if s.Status.Code == codes.Error {
			t.Errorf("%s is marked as an error", s.Name)
		}
	}
	want(t, dock, map[string]any{"spacedemo.docking.status": "landed"})
	want(t, land, map[string]any{"http.route": "/reservations/{id}/landing", "http.request.method": "POST", "spacedemo.landing.result": "landed"})
	want(t, client, map[string]any{"url.template": "/reservations/{id}/landing"})
	for _, s := range []tracetest.SpanStub{auth, grant} {
		want(t, s, map[string]any{"spacedemo.clearance.decision": "granted", "spacedemo.check.length.passed": true,
			"spacedemo.check.length.required": 40.0, "spacedemo.check.length.limit": 50.0, "spacedemo.check.bay.limit": 1.0})
	}
	want(t, grant, map[string]any{"spacedemo.station.bays.free": int64(1)})
}

func TestAllianceDenialNeverReachesTheStation(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.pilot.Ship.Alliance = domain.Neutral
	if res := w.pilot.Dock(t.Context(), plan()); res.Outcome != domain.DockingDenied || res.Retryable {
		t.Fatalf("got %+v", res)
	}
	dock := w.find(t, "dock", trace.SpanKindInternal)
	want(t, dock, map[string]any{"spacedemo.docking.status": "denied", "spacedemo.clearance.denial.reason": "alliance_mismatch"})
	for _, s := range w.spans.GetSpans() {
		if s.SpanKind == trace.SpanKindServer && s.Status.Code == codes.Error {
			t.Errorf("%s: saying no is not an error", s.Name)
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
	if res.Outcome != domain.DockingExpired || !res.Retryable {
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
	want(t, exp, map[string]any{"spacedemo.voyage.id": "v1", "spacedemo.clearance.id": res.Clearance.ClearanceID})
	if dock := w.find(t, "dock", trace.SpanKindInternal); dock.Status.Code != codes.Error || dock.Status.Description == "" {
		t.Errorf("a ship that did not land should say why in its status: %+v", dock.Status)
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
	if res := w.pilot.Dock(t.Context(), p); res.Outcome != domain.DockingRefused {
		t.Fatalf("got %+v", res)
	}
	want(t, w.find(t, "POST /reservations/{id}/landing", trace.SpanKindServer),
		map[string]any{"spacedemo.landing.result": "wrong_bay", "spacedemo.bay.requested_id": "P9", "spacedemo.bay.id": "P1"})
}

func TestUnreachableStationIsAnError(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.stop()
	if res := w.pilot.Dock(t.Context(), plan()); res.Outcome != domain.DockingFailed {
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
	if err := w.pilot.Stay(ctx, res, p.Manifest, func(ctx context.Context) { _ = Sleep(ctx, time.Hour) }); err != nil {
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
	}{{"4.2.0", "cryogenics", true}, {"4.2.0", "ore", false}, {"4.1.3", "cryogenics", false}, {"4.2.1", "cryogenics", false}} {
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
		if s.Autonomous() && s.NavFirmware == "4.2.0" {
			classes[s.Class], collars[s.Collar] = true, true
		}
	}
	for _, s := range u.Ships {
		if s.Autonomous() && s.NavFirmware != "4.2.0" {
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
		if hazard[c.Hazard] == nil {
			hazard[c.Hazard] = map[string]bool{}
		}
		hazard[c.Hazard][c.Name] = true
		if c.Name == "cryogenics" {
			cryo = c.Hazard
		}
	}
	if len(hazard[cryo]) < 2 {
		t.Error("cryogenics is the only cargo in its hazard class")
	}
}

// script makes the radio lose the replies or requests it is told to, in order.
func (w *world) script(rolls ...float64) {
	radio := &Radio{Base: http.DefaultTransport, Storm: func() bool { return true }, Chance: func() float64 {
		if len(rolls) == 0 {
			return 1
		}
		c := rolls[0]
		rolls = rolls[1:]
		return c
	}}
	w.pilot.Client = api.NewClient(time.Second, radio)
}

func TestLostRepliesDoNotBookTwice(t *testing.T) {
	const requestLost, replyLost, delivered = 0.0, 0.2, 1.0
	w := newWorld(t, time.Minute)
	w.script(replyLost, requestLost, delivered, replyLost, delivered)
	p := plan()
	res := w.pilot.Dock(t.Context(), p)
	if res.Outcome != domain.DockingLanded || !res.Clearance.Replayed {
		t.Fatalf("got %+v", res)
	}
	if n := len(w.station.Ledger.Occupants()); n != 1 {
		t.Fatalf("%d bays held", n)
	}
	want(t, w.find(t, "dock", trace.SpanKindInternal), map[string]any{"spacedemo.comms.resends": int64(3)})
	resent := map[string]bool{}
	for _, s := range w.spans.GetSpans() {
		if s.SpanKind == trace.SpanKindClient && attr(s, "http.request.resend_count") != nil {
			resent[s.Name] = true
		}
	}
	if !resent["POST /clearances"] || !resent["POST /reservations/{id}/landing"] {
		t.Errorf("resends should be visible on client spans: %v", resent)
	}
	w.script(replyLost)
	if err := w.pilot.Depart(t.Context(), res, p.Manifest); err != nil || len(w.station.Ledger.Occupants()) != 0 {
		t.Fatalf("departure: %v", err)
	}
}

func TestShipThatNeverHearsItLandedGivesTheBayBack(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.script(1, 0.2, 0.2, 0.2, 0.2)
	if res := w.pilot.Dock(t.Context(), plan()); res.Outcome != domain.DockingFailed {
		t.Fatalf("got %+v", res)
	}
	if n := len(w.station.Ledger.Occupants()); n != 0 {
		t.Fatalf("%d bays leaked", n)
	}
}

func TestMaydayAndVictimLinkToEachOther(t *testing.T) {
	w := newWorld(t, time.Minute)
	victim := *w.pilot
	victim.Ship.ID = "victim"
	done := make(chan Result)
	reserved := make(chan struct{})
	release := make(chan struct{})
	victim.Sleep = func(context.Context, time.Duration) error { close(reserved); <-release; return nil }
	go func() { done <- victim.Dock(context.Background(), plan()) }()
	<-reserved

	p := plan()
	p.Mayday = true
	w.pilot.Ship.Alliance = "meridian" // a mayday overrides alliances
	hurt := w.pilot.Dock(t.Context(), p)
	close(release)
	bumped := <-done
	if hurt.Outcome != domain.DockingLanded || bumped.Outcome != domain.DockingBumped || !bumped.Retryable {
		t.Fatalf("mayday=%s victim=%s", hurt.Outcome, bumped.Outcome)
	}
	linked := func(from, to trace.TraceID) bool {
		for range 200 {
			for _, s := range w.spans.GetSpans() {
				for _, l := range s.Links {
					if s.SpanContext.TraceID() == from && l.SpanContext.TraceID() == to {
						return true
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		return false
	}
	if !linked(hurt.Span.TraceID(), bumped.Span.TraceID()) || !linked(bumped.Span.TraceID(), hurt.Span.TraceID()) {
		t.Error("the two traces should link both ways")
	}
	for _, s := range w.spans.GetSpans() {
		if s.Name == "POST /clearances" && s.SpanKind == trace.SpanKindServer && attr(s, "spacedemo.mayday") == true {
			want(t, s, map[string]any{"spacedemo.check.alliance.passed": false, "spacedemo.clearance.alliance_override": true,
				"spacedemo.clearance.bumped.ship_id": "victim"})
		}
	}
}

func TestTurnaround(t *testing.T) {
	w := newWorld(t, time.Minute)
	p := plan()
	res := w.pilot.Dock(t.Context(), p)
	w.pilot.Turnaround(t.Context(), res, p.Manifest)
	turn := w.find(t, "turnaround", trace.SpanKindInternal)
	want(t, turn, map[string]any{"spacedemo.turnaround.held_up_by": "customs", "spacedemo.customs.result": "cleared"})
	inspection := w.find(t, "POST /inspections", trace.SpanKindServer)
	if inspection.SpanContext.TraceID() != turn.SpanContext.TraceID() {
		t.Error("the inspection should be in the turnaround trace")
	}

	w.customs.Close()
	w.spans.Reset()
	if err := w.pilot.Stay(t.Context(), res, p.Manifest, func(ctx context.Context) { w.pilot.Turnaround(ctx, res, p.Manifest) }); err != nil {
		t.Fatalf("a customs outage must not strand the ship: %v", err)
	}
	turn = w.find(t, "turnaround", trace.SpanKindInternal)
	want(t, turn, map[string]any{"error.type": "customs_unreachable"})
	if turn.Status.Code != codes.Error {
		t.Error("a customs outage is an error")
	}
}

func TestHiddenCargoShowsOnlyOnTheScales(t *testing.T) {
	w := newWorld(t, time.Minute)
	p := plan()
	p.HiddenCargo = true
	w.pilot.Dock(t.Context(), p)
	land := w.find(t, "POST /reservations/{id}/landing", trace.SpanKindServer)
	if d, _ := attr(land, "spacedemo.bay.mass_discrepancy_t").(float64); d < 10 {
		t.Errorf("discrepancy %v", d)
	}
	if attr(w.find(t, "dock", trace.SpanKindInternal), "spacedemo.bay.measured_mass_t") != nil {
		t.Error("the smuggler's own span should not confess")
	}
}

func TestNoSpanLosesAttributes(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.pilot.Dock(t.Context(), plan())
	for _, s := range w.spans.GetSpans() {
		if s.DroppedAttributes > 0 {
			t.Errorf("%s dropped %d attributes", s.Name, s.DroppedAttributes)
		}
	}
}

func TestLateResendIsNotReportedAsAnOutage(t *testing.T) {
	w := newWorld(t, 20*time.Millisecond)
	p := plan()
	req := api.ClearanceRequest{RequestID: "SAMEREQUEST", StationID: "pin", Attempt: 1, Ship: w.pilot.Ship, Manifest: p.Manifest}
	var out api.ClearanceResponse
	send := func() error {
		return api.Post(t.Context(), w.pilot.Client, w.pilot.AuthorityURL, "/clearances", "/clearances", req, &out)
	}
	if err := send(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	w.spans.Reset()
	var se *api.StatusError
	if err := send(); !errors.As(err, &se) || se.Status != http.StatusConflict || se.Code != "duplicate_clearance" {
		t.Fatalf("got %v", err)
	}
	s := w.find(t, "POST /clearances", trace.SpanKindServer)
	want(t, s, map[string]any{"error.type": "duplicate_clearance"})
	if s.Status.Code == codes.Error {
		t.Error("the station answered, so this is not a fault")
	}
}

func TestEveryUnsuccessfulDockExplainsItself(t *testing.T) {
	message := func(w *world, p Plan) (string, tracetest.SpanStub) {
		w.spans.Reset()
		w.pilot.Dock(t.Context(), p)
		dock := w.find(t, "dock", trace.SpanKindInternal)
		msg, _ := attr(dock, "spacedemo.docking.description").(string)
		return msg, dock
	}
	w := newWorld(t, 50*time.Millisecond)
	late := plan()
	late.Approach = 160 * time.Millisecond
	msg, dock := message(w, late)
	if !strings.HasPrefix(msg, "Arrived 0.1 s after the clearance for bay P1 expired") {
		t.Errorf("late: %q", msg)
	}
	want(t, dock, map[string]any{"spacedemo.docking.status": "expired", "spacedemo.docking.reason": "clearance_expired"})
	want(t, w.find(t, "POST /reservations/{id}/landing", trace.SpanKindServer),
		map[string]any{"spacedemo.docking.status": "expired", "spacedemo.docking.reason": "clearance_expired", "spacedemo.docking.description": msg})
	if left, _ := attr(dock, "spacedemo.clearance.remaining_s").(float64); left >= 0 {
		t.Errorf("a late dock should show how late: %v", left)
	}
	client := w.find(t, "POST /reservations/{id}/landing", trace.SpanKindClient)
	want(t, client, map[string]any{"spacedemo.docking.status": "expired", "spacedemo.docking.reason": "clearance_expired", "spacedemo.docking.description": msg})
	if client.Status.Description != msg || dock.Status.Description != msg {
		t.Errorf("status messages: client %q, dock %q", client.Status.Description, dock.Status.Description)
	}
	wrong := plan()
	wrong.BayID = "P9"
	if msg, _ := message(w, wrong); msg != "Tried to land at bay P9 but was assigned bay P1" {
		t.Errorf("wrong bay: %q", msg)
	}
	w = newWorld(t, time.Minute)
	w.pilot.Ship.LengthM = 90
	big := plan()
	big.Manifest.Passengers = 11
	msg, dock = message(w, big)
	want(t, dock, map[string]any{"spacedemo.docking.status": "denied", "spacedemo.docking.reason": "ship_too_long"})
	if msg != "Denied clearance: the ship is 90 m long and the longest bay takes 50 m; there are 11 passengers and room for 10" {
		t.Errorf("denied: %q", msg)
	}
	w.pilot.Ship.Alliance = "meridian"
	if msg, _ := message(w, plan()); msg != "Denied clearance: this station only accepts helion ships and this ship is meridian" {
		t.Errorf("alliance: %q", msg)
	}
}

func TestDenialStatusCodes(t *testing.T) {
	w := newWorld(t, time.Minute)
	check := func(name string, status int64, reason string, retryable bool, spans ...string) {
		t.Helper()
		w.spans.Reset()
		res := w.pilot.Dock(t.Context(), plan())
		if res.Outcome != domain.DockingDenied || res.Retryable != retryable {
			t.Fatalf("%s: %+v", name, res)
		}
		for _, span := range spans {
			client := w.find(t, span, trace.SpanKindClient)
			want(t, client, map[string]any{"http.response.status_code": status, "spacedemo.docking.status": "denied", "spacedemo.docking.reason": reason})
			if client.Status.Code != codes.Error || !strings.HasPrefix(client.Status.Description, "Denied clearance: ") {
				t.Errorf("%s: %s status %+v", name, span, client.Status)
			}
			server := w.find(t, span, trace.SpanKindServer)
			want(t, server, map[string]any{"http.response.status_code": status})
			if server.Status.Code == codes.Error {
				t.Errorf("%s: saying no is not an error for %s", name, span)
			}
		}
	}
	first := w.pilot.Dock(t.Context(), plan())
	if first.Outcome != domain.DockingLanded {
		t.Fatal(first.Outcome)
	}
	check("full", http.StatusConflict, "station_full", true, "POST /clearances", "POST /reservations")
	w.pilot.Ship.LengthM = 90
	check("too long", http.StatusConflict, "ship_too_long", false, "POST /clearances", "POST /reservations")
	w.pilot.Ship.Alliance = "meridian"
	check("alliance", http.StatusForbidden, "alliance_mismatch", false, "POST /clearances")
}

func TestEchoRepeatsWithoutBookingTwice(t *testing.T) {
	w := newWorld(t, time.Minute)
	p := plan()
	p.Echo = true
	if res := w.pilot.Dock(t.Context(), p); res.Outcome != domain.DockingLanded {
		t.Fatalf("got %+v", res)
	}
	if n := len(w.station.Ledger.Occupants()); n != 1 {
		t.Errorf("%d bays held", n)
	}
	fresh, repeats := 0, 0
	for range 200 { // server spans end just after the client sees the response
		fresh, repeats = 0, 0
		for _, s := range w.spans.GetSpans() {
			if s.Name == "POST /clearances" && s.SpanKind == trace.SpanKindServer {
				if attr(s, "spacedemo.request.replayed") == true {
					repeats++
				} else {
					fresh++
				}
			}
		}
		if fresh+repeats == 5 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if fresh != 1 || repeats != 4 {
		t.Errorf("fresh=%d repeats=%d", fresh, repeats)
	}
}

func TestLeakingRegistryGetsSlowerUntilFixed(t *testing.T) {
	w := newWorld(t, time.Minute)
	reserve := func() (lookup float64, entries int64) {
		w.spans.Reset()
		w.pilot.Dock(t.Context(), plan())
		s := w.find(t, "POST /reservations", trace.SpanKindServer)
		return attr(s, "spacedemo.station.registry.lookup.duration_s").(float64), attr(s, "spacedemo.station.registry.entries").(int64)
	}
	w.conditions.RegistryLeak = true
	d1, n1 := reserve()
	d2, n2 := reserve()
	if d1 < 0.02 || d2 < 0.04 || n2 <= n1 {
		t.Errorf("should climb: %v/%d then %v/%d", d1, n1, d2, n2)
	}
	w.conditions.RegistryLeak = false
	if d, n := reserve(); d > 0.01 || n > 2 {
		t.Errorf("still slow after the fix: %v/%d", d, n)
	}
}

func TestInspectorIncidents(t *testing.T) {
	for _, tc := range []struct {
		name       string
		conditions control.Directives
		min, max   float64
	}{
		{"normal", control.Directives{}, 0.030, 0.031},
		{"slow", control.Directives{SlowInspector: "inspector-1"}, 0.092, 0.093},
		{"another inspector is slow", control.Directives{SlowInspector: "inspector-2"}, 0.030, 0.031},
		{"lax", control.Directives{LaxInspector: "inspector-1", LaxAlliance: "helion"}, 0, 0.001},
		{"lax with another alliance", control.Directives{LaxInspector: "inspector-1", LaxAlliance: "meridian"}, 0.030, 0.031},
	} {
		w := newWorld(t, time.Minute)
		w.conditions = tc.conditions
		p := plan()
		w.pilot.Turnaround(t.Context(), w.pilot.Dock(t.Context(), p), p.Manifest)
		s := w.find(t, "turnaround", trace.SpanKindInternal)
		want(t, s, map[string]any{"spacedemo.customs.inspector.id": "inspector-1", "spacedemo.customs.result": "cleared"})
		if d, _ := attr(s, "spacedemo.customs.inspection.duration_s").(float64); d < tc.min || d > tc.max {
			t.Errorf("%s: took %v", tc.name, d)
		}
	}
}

func TestPumpFaultNeedsHazardousCargo(t *testing.T) {
	for hazard, fails := range map[int]bool{0: false, 1: true} {
		w := newWorld(t, time.Minute)
		w.conditions.PumpFault = true
		p := plan()
		p.Manifest.HazardClass = hazard
		w.pilot.Turnaround(t.Context(), w.pilot.Dock(t.Context(), p), p.Manifest)
		pump := w.find(t, "POST /reservations/{id}/refuelling", trace.SpanKindServer)
		if (pump.Status.Code == codes.Error) != fails {
			t.Errorf("hazard %d: %+v", hazard, pump.Status)
		}
		if !fails {
			want(t, pump, map[string]any{"spacedemo.refuelling.result": "refuelled"})
			continue
		}
		want(t, pump, map[string]any{"spacedemo.refuelling.result": "pump_stopped", "spacedemo.manifest.hazard_class": int64(1), "spacedemo.station.id": "pin"})
		want(t, w.find(t, "turnaround", trace.SpanKindInternal), map[string]any{"error.type": "pump_stopped"})
		if client := w.find(t, "POST /reservations/{id}/refuelling", trace.SpanKindClient); !strings.Contains(client.Status.Description, "pump stopped") {
			t.Errorf("the failing call should say what happened: %+v", client.Status)
		}
	}
}
