package ship

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/control"
	"spaceport/internal/domain"

	"go.opentelemetry.io/otel/trace"
)

// direct connects the pilot to a stand-in for traffic control that always gives the same directives.
func (w *world) direct(t *testing.T, d control.Directives) (flights func() []control.Flight) {
	t.Helper()
	var mu sync.Mutex
	var reported []control.Flight
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var in control.CheckIn
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Flight != nil {
			mu.Lock()
			reported = append(reported, *in.Flight)
			mu.Unlock()
		}
		api.Write(rw, http.StatusOK, d)
	}))
	t.Cleanup(srv.Close)
	w.pilot.Link = control.NewLink(srv.URL, control.Status{ID: w.pilot.Ship.ID, Role: "ship"}, nil)
	go w.pilot.Link.Run(t.Context())
	for range 200 {
		if w.pilot.Link.Directives() == d {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return func() []control.Flight {
		mu.Lock()
		defer mu.Unlock()
		return append([]control.Flight(nil), reported...)
	}
}

func TestFlyMakesVoyagesWithTheFirmwareItIsGiven(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.direct(t, control.Directives{Firmware: domain.FixedFirmware})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { w.pilot.Fly(ctx); close(done) }()
	depart := w.find(t, "depart", trace.SpanKindInternal)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the ship did not stop")
	}
	want(t, depart, map[string]any{"spacedemo.ship.nav_firmware": domain.FixedFirmware, "spacedemo.departure.result": "departed"})
	if n := len(w.station.Ledger.Occupants()); n != 0 {
		t.Errorf("%d bays still held", n)
	}
}

func TestCharterFliesEachOrderOnce(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.pilot.Universe.Alliances = []domain.Alliance{{ID: "helion"}}
	flights := w.direct(t, control.Directives{Order: &domain.Order{ID: "flt-1", Callsign: "Ada", Class: "courier", Alliance: "helion",
		Firmware: "4.1.3", StationID: "pin", CargoType: "ore", CargoMassT: 5, Passengers: 1}})
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	w.pilot.Charter(ctx)

	docks := 0
	for _, s := range w.spans.GetSpans() {
		if s.Name == "dock" {
			docks++
		}
	}
	if docks != 1 {
		t.Errorf("flew %d times", docks)
	}
	want(t, w.find(t, "dock", trace.SpanKindInternal), map[string]any{"spacedemo.ship.name": "Ada", "spacedemo.docking.status": "landed"})
	got := flights()
	if len(got) == 0 || got[0].State != "done" || got[0].Outcome != domain.DockingLanded || got[0].TraceID == "" {
		t.Errorf("reported %+v", got)
	}
}

func TestCustomsIncidentsSpareScenarioShips(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.conditions = control.Directives{SlowInspector: "inspector-1", LaxInspector: "inspector-1", LaxAlliance: "helion"}
	w.pilot.Ship.ID = "scenario"
	p := plan()
	w.pilot.Turnaround(t.Context(), w.pilot.Dock(t.Context(), p), p.Manifest)
	s := w.find(t, "turnaround", trace.SpanKindInternal)
	if d, _ := attr(s, "spacedemo.customs.inspection.duration_s").(float64); d < 0.030 || d > 0.031 {
		t.Errorf("inspection took %v", d)
	}
}

func TestInterruptedRefuellingIsNotReportedAsDone(t *testing.T) {
	w := newWorld(t, time.Minute)
	w.station.Timings.Refuelling = domain.Range{Min: time.Hour, Max: time.Hour}
	p := plan()
	res := w.pilot.Dock(t.Context(), p)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	w.pilot.Turnaround(ctx, res, p.Manifest)
	pump := w.find(t, "POST /reservations/{id}/refuelling", trace.SpanKindServer)
	want(t, pump, map[string]any{"spacedemo.refuelling.result": nil, "error.type": "cancelled"})
}
