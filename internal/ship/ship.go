// Package ship flies one ship: it requests clearance, approaches, lands, is serviced and departs.
package ship

import (
	"context"
	crand "crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/control"
	"spaceport/internal/domain"
	"spaceport/internal/logbook"
	"spaceport/internal/telemetry"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	OutcomeLanded  = "landed"
	OutcomeDenied  = "denied"
	OutcomeExpired = "expired"
	OutcomeBumped  = "bumped"
	OutcomeRefused = "refused"
	OutcomeFailed  = "failed"

	maxAttempts = 3
)

// Pilot flies one ship. Ship is fixed for the length of a voyage.
type Pilot struct {
	Ship         domain.Ship
	Universe     *domain.Universe
	AuthorityURL string
	Client       *http.Client // radio: short messages that storms can lose
	Wired        *http.Client // docked services, which take a while and need no radio
	Sleep        func(context.Context, time.Duration) error
	Link         *control.Link
	Weather      func() string
}

// Sleep waits for d or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Plan is one attempt to dock.
type Plan struct {
	StationID   string
	Manifest    domain.Manifest
	Attempt     int
	Approach    time.Duration // 0 lets the navigation computer decide
	BayID       string        // overrides the assigned bay when set
	Previous    trace.SpanContext
	Mayday      bool
	HiddenCargo bool // the ship weighs more than its manifest says
	Echo        bool // a faulty radio repeats granted requests
}

type Result struct {
	Outcome    string
	Clearance  api.ClearanceResponse
	Span       trace.SpanContext
	RetryAfter time.Duration
	Retryable  bool
}

func NewVoyageID() string { return "voy-" + crand.Text()[:12] }

func (p *Pilot) phase(name, stationID string, length time.Duration, fn func(*control.Status)) {
	p.Link.Update(func(s *control.Status) {
		s.Name, s.Class, s.Alliance = p.Ship.Name, p.Ship.Class, p.Ship.Alliance
		s.Phase, s.StationID, s.PhaseSince, s.PhaseSeconds = name, stationID, time.Now(), length.Seconds()
		if fn != nil {
			fn(s)
		}
	})
}

// Dock makes one docking attempt in its own trace.
func (p *Pilot) Dock(ctx context.Context, plan Plan) Result {
	started := time.Now()
	opts := []trace.SpanStartOption{trace.WithNewRoot()}
	if plan.Previous.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: plan.Previous}))
	}
	ctx, span := telemetry.Tracer().Start(ctx, "dock", opts...)
	defer span.End()
	span.SetAttributes(telemetry.Ship(p.Ship)...)
	span.SetAttributes(telemetry.Manifest(p.Ship, plan.Manifest)...)
	span.SetAttributes(telemetry.AttemptNumber.Int(plan.Attempt), telemetry.Mayday.Bool(plan.Mayday),
		attribute.String("spacedemo.station.id", plan.StationID))
	if p.Weather != nil {
		span.SetAttributes(telemetry.Weather.String(p.Weather()))
	}
	if st, ok := p.Universe.Station(plan.StationID); ok {
		span.SetAttributes(telemetry.Station(st)...)
	}
	p.phase("requesting", plan.StationID, 0, func(s *control.Status) {
		s.Mayday, s.BayID, s.ExpiresAt, s.TraceID = plan.Mayday, "", nil, span.SpanContext().TraceID().String()
	})

	res := Result{Span: span.SpanContext()}
	resends := 0
	finish := func(outcome, reason, description string) Result {
		res.Outcome = outcome
		if outcome != OutcomeLanded {
			// The ship did not do what it set out to, whoever was at fault.
			span.SetStatus(codes.Error, description)
			span.SetAttributes(attribute.String("error.type", reason))
		}
		if outcome != OutcomeLanded && outcome != OutcomeFailed {
			// Logged inside the span so the reason appears on the trace's timeline.
			slog.WarnContext(ctx, description, string(telemetry.DockingStatus), outcome, string(telemetry.DockingReason), reason)
		}
		span.SetAttributes(telemetry.Docking(outcome, reason, description)...)
		span.SetAttributes(telemetry.Resends.Int(resends),
			telemetry.DockingDuration.Float64(time.Since(started).Seconds()))
		p.Link.Update(func(s *control.Status) { s.LastOutcome, s.ExpiresAt = outcome, nil })
		return res
	}
	fail := func(kind string, err error) Result {
		slog.ErrorContext(ctx, "docking failed", "error", err)
		description := err.Error()
		var se *api.StatusError
		if errors.As(err, &se) && se.Message != "" {
			description = se.Message
		}
		return finish(OutcomeFailed, kind, description)
	}

	clr := &res.Clearance
	logbook.Info("comms", "requesting clearance at %s", plan.StationID)
	req := api.ClearanceRequest{RequestID: crand.Text(), StationID: plan.StationID, Attempt: plan.Attempt,
		Ship: p.Ship, Manifest: plan.Manifest, Mayday: plan.Mayday}
	n, err := api.PostRetry(ctx, p.Client, p.AuthorityURL, "/clearances", "/clearances", req, clr)
	if plan.Echo && err == nil {
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				_ = api.Post(ctx, p.Client, p.AuthorityURL, "/clearances", "/clearances", req, &api.ClearanceResponse{})
			})
		}
		wg.Wait()
	}
	resends += n
	if err != nil && !api.WasDenied(err, *clr) {
		return fail(errorType(err), err)
	}
	span.SetAttributes(telemetry.ClearanceID.String(clr.ClearanceID), telemetry.Decision.String(clr.Decision))
	if clr.Decision != api.Granted || clr.Bay == nil {
		logbook.Info("comms", "clearance denied by %s", plan.StationID)
		span.SetAttributes(telemetry.Denial(clr.DenialReasons, clr.Retryable)...)
		res.Retryable, res.RetryAfter = clr.Retryable, time.Duration(clr.RetryAfterSeconds*float64(time.Second))
		return finish(OutcomeDenied, denialReason(clr.DenialReasons), domain.Explain(clr.DenialReasons, clr.Checks))
	}
	logbook.Info("comms", "cleared for bay %s", clr.Bay.ID)
	span.SetAttributes(telemetry.Bay(*clr.Bay)...)
	span.SetAttributes(telemetry.TTL.Float64(clr.TTLSeconds))
	if b := clr.Bumped; b != nil {
		span.SetAttributes(telemetry.BumpedClearance.String(b.ClearanceID), telemetry.BumpedShip.String(b.ShipID))
	}

	flown, corrections, err := p.approach(ctx, plan, *clr)
	span.SetAttributes(telemetry.ApproachDuration.Float64(flown.Seconds()), telemetry.Corrections.Int(corrections))
	if err != nil {
		return fail("cancelled", err)
	}

	bay := clr.Bay.ID
	if plan.BayID != "" {
		bay = plan.BayID
	}
	mass := domain.GrossMassT(p.Ship, plan.Manifest) * (0.997 + 0.006*rand.Float64())
	if plan.HiddenCargo {
		mass *= 1.15 + 0.15*rand.Float64()
	}
	p.phase("landing", plan.StationID, 0, nil)
	var landing api.StatusResponse
	n, err = api.PostRetry(ctx, p.Client, clr.StationURL, "/reservations/{id}/landing", "/reservations/"+clr.ClearanceID+"/landing",
		api.LandingRequest{ShipID: p.Ship.ID, BayID: bay, TouchdownMassT: mass}, &landing)
	resends += n
	var se *api.StatusError
	if errors.As(err, &se) && se.RemainingSeconds != nil {
		span.SetAttributes(telemetry.Remaining.Float64(*se.RemainingSeconds))
	}
	switch {
	case err == nil:
		logbook.Info("helm", "landed at bay %s", bay)
		span.SetAttributes(telemetry.LandingResult.String(landing.Status), telemetry.Remaining.Float64(landing.RemainingSeconds))
		return finish(OutcomeLanded, "", fmt.Sprintf("Landed at bay %s with %.1f s to spare", bay, landing.RemainingSeconds))
	case errors.As(err, &se) && se.Status == http.StatusGone:
		logbook.Warn("helm", "landing refused at bay %s, going around", bay)
		span.SetAttributes(telemetry.LandingResult.String(se.Code))
		res.Retryable = true
		if se.Code == "clearance_bumped" {
			return finish(OutcomeBumped, se.Code, se.Message)
		}
		return finish(OutcomeExpired, se.Code, se.Message)
	case errors.As(err, &se) && se.Status == http.StatusConflict:
		logbook.Warn("helm", "landing refused at bay %s", bay)
		span.SetAttributes(telemetry.LandingResult.String(se.Code))
		return finish(OutcomeRefused, se.Code, se.Message)
	case !errors.As(err, &se):
		// The station may have recorded the landing, so give the bay back.
		_ = p.Depart(context.WithoutCancel(ctx), res, plan.Manifest)
	}
	return fail(errorType(err), err)
}

func (p *Pilot) approach(ctx context.Context, plan Plan, clr api.ClearanceResponse) (time.Duration, int, error) {
	ctx, span := telemetry.Tracer().Start(ctx, "approach")
	defer span.End()
	planned, corrections := navigate(p.Ship, plan.Manifest, p.Universe.Timings)
	if plan.Approach > 0 {
		planned = plan.Approach
	}
	span.SetAttributes(telemetry.Ship(p.Ship)...)
	span.SetAttributes(telemetry.Manifest(p.Ship, plan.Manifest)...)
	span.SetAttributes(telemetry.Bay(*clr.Bay)...)
	span.SetAttributes(telemetry.ClearanceID.String(clr.ClearanceID), telemetry.TTL.Float64(clr.TTLSeconds),
		attribute.String("spacedemo.station.id", clr.StationID))
	p.phase("approaching", plan.StationID, planned, func(s *control.Status) { s.BayID, s.ExpiresAt = clr.Bay.ID, clr.ExpiresAt })
	start := time.Now()
	err := p.Sleep(ctx, planned)
	flown := time.Since(start)
	logbook.Info("nav", "approach complete, %d course corrections", corrections)
	span.SetAttributes(telemetry.ApproachDuration.Float64(flown.Seconds()), telemetry.Corrections.Int(corrections))
	return flown, corrections, err
}

// navigate holds the demo's planted fault: one firmware version flies badly with one cargo type.
func navigate(s domain.Ship, m domain.Manifest, t domain.Timings) (time.Duration, int) {
	if s.NavFirmware == "4.2.0" && m.CargoType == "cryogenics" {
		return t.SlowApproach.Pick(), 14 + rand.IntN(9)
	}
	return t.Approach.Pick(), 1 + rand.IntN(4)
}

// Turnaround refuels and clears customs in parallel. A failed service is recorded but never strands the ship.
func (p *Pilot) Turnaround(ctx context.Context, docked Result, m domain.Manifest) {
	clr := docked.Clearance
	ctx, span := telemetry.Tracer().Start(ctx, "turnaround", trace.WithNewRoot(), trace.WithLinks(trace.Link{SpanContext: docked.Span}))
	defer span.End()
	p.describe(span, clr, m)
	p.phase("servicing", clr.StationID, 0, func(s *control.Status) { s.TraceID = span.SpanContext().TraceID().String() })

	service := func(path string) (api.ServiceResponse, time.Duration, error) {
		start := time.Now()
		var out api.ServiceResponse
		err := api.Post(ctx, p.Wired, clr.StationURL, "/reservations/{id}/"+path, "/reservations/"+clr.ClearanceID+"/"+path,
			api.DepartureRequest{ShipID: p.Ship.ID}, &out)
		return out, time.Since(start), err
	}
	var wg sync.WaitGroup
	var fuelTime, customsTime time.Duration
	var fuelErr, customsErr error
	var customs api.ServiceResponse
	start := time.Now()
	wg.Go(func() { _, fuelTime, fuelErr = service("refuelling") })
	wg.Go(func() { customs, customsTime, customsErr = service("customs") })
	wg.Wait()

	heldUpBy := "refuelling"
	if customsTime > fuelTime {
		heldUpBy = "customs"
	}
	span.SetAttributes(telemetry.HeldUpBy.String(heldUpBy), telemetry.TurnaroundTime.Float64(time.Since(start).Seconds()),
		telemetry.RefuelTime.Float64(fuelTime.Seconds()), telemetry.CustomsTime.Float64(customsTime.Seconds()))
	if customsErr == nil {
		span.SetAttributes(telemetry.CustomsResult.String(customs.Result), telemetry.CustomsQueueTime.Float64(customs.QueuedSeconds),
			telemetry.InspectionTime.Float64(customs.InspectionSeconds), telemetry.InspectorID.String(customs.Inspector))
	}
	if err := errors.Join(fuelErr, customsErr); err != nil {
		span.SetAttributes(attribute.String("error.type", errorType(err)))
		span.SetStatus(codes.Error, err.Error())
	}
}

// Depart frees the bay in a trace linked to the docking.
func (p *Pilot) Depart(ctx context.Context, docked Result, m domain.Manifest) error {
	clr := docked.Clearance
	ctx, span := telemetry.Tracer().Start(ctx, "depart", trace.WithNewRoot(), trace.WithLinks(trace.Link{SpanContext: docked.Span}))
	defer span.End()
	p.describe(span, clr, m)
	var out api.StatusResponse
	n, err := api.PostRetry(ctx, p.Client, clr.StationURL, "/reservations/{id}/departure", "/reservations/"+clr.ClearanceID+"/departure",
		api.DepartureRequest{ShipID: p.Ship.ID}, &out)
	span.SetAttributes(telemetry.Resends.Int(n))
	if err != nil {
		span.SetAttributes(attribute.String("error.type", errorType(err)))
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	logbook.Info("helm", "departed bay %s", clr.Bay.ID)
	span.SetAttributes(telemetry.DepartureResult.String(out.Status))
	return nil
}

func (p *Pilot) describe(span trace.Span, clr api.ClearanceResponse, m domain.Manifest) {
	span.SetAttributes(telemetry.Ship(p.Ship)...)
	span.SetAttributes(telemetry.Manifest(p.Ship, m)...)
	if st, ok := p.Universe.Station(clr.StationID); ok {
		span.SetAttributes(telemetry.Station(st)...)
	}
	if clr.Bay != nil {
		span.SetAttributes(telemetry.Bay(*clr.Bay)...)
	}
	span.SetAttributes(telemetry.ClearanceID.String(clr.ClearanceID))
}

// Stay runs while in the bay, then departs even if ctx ends, so the bay is always freed.
func (p *Pilot) Stay(ctx context.Context, docked Result, m domain.Manifest, during func(context.Context)) error {
	p.phase("docked", docked.Clearance.StationID, 0, nil)
	during(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	return p.Depart(ctx, docked, m)
}

// Fly makes voyages until ctx ends.
func (p *Pilot) Fly(ctx context.Context) {
	original := p.Ship.NavFirmware
	loaded := ""
	for {
		transit := p.Universe.Timings.Transit.Pick()
		p.phase("transit", "", transit, func(s *control.Status) { s.BayID = "" })
		if p.Sleep(ctx, transit) != nil {
			return
		}
		// Conditions are read once, so they cannot change part way through a voyage.
		d := p.Link.Directives()
		voyage := *p
		voyage.Ship.NavFirmware = original
		if d.Firmware != "" {
			voyage.Ship.NavFirmware = d.Firmware
		}
		if fw := voyage.Ship.NavFirmware; fw != loaded {
			logbook.Info("nav", "firmware %s loaded", fw)
			loaded = fw
		}
		voyage.voyage(ctx, d)
	}
}

func (p *Pilot) voyage(ctx context.Context, d control.Directives) {
	m, stationID := p.randomManifest(), p.randomStation()
	if d.LoiterAt != "" {
		stationID = d.LoiterAt
	}
	logbook.Info("cargo", "%s aboard, %.0f t, %d passengers", m.CargoType, m.CargoMassT, m.Passengers)
	var previous trace.SpanContext
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res := p.Dock(ctx, Plan{StationID: stationID, Manifest: m, Attempt: attempt, Previous: previous, HiddenCargo: d.HiddenCargo, Echo: d.Echo})
		if res.Outcome == OutcomeLanded {
			err := p.Stay(ctx, res, m, func(ctx context.Context) {
				p.Turnaround(ctx, res, m)
				if d.LoiterAt != "" {
					p.phase("docked", stationID, 0, nil)
					_ = p.Sleep(ctx, p.Universe.Timings.Loiter.Pick())
				}
			})
			if err != nil {
				slog.Error("departure failed", "error", err)
			}
			return
		}
		if !res.Retryable {
			return
		}
		p.phase("holding", stationID, res.RetryAfter, nil)
		if p.Sleep(ctx, res.RetryAfter) != nil {
			return
		}
		previous = res.Span
	}
}

// Charter waits for orders from the map and flies each one once.
func (p *Pilot) Charter(ctx context.Context) {
	last := ""
	idle := func() { p.phase("idle", "", 0, func(s *control.Status) { s.BayID, s.Mayday = "", false }) }
	idle()
	for p.Sleep(ctx, 200*time.Millisecond) == nil {
		o := p.Link.Directives().Order
		if o == nil || o.ID == last || p.Universe.ValidateOrder(*o) != nil {
			continue
		}
		last = o.ID
		flight := *p
		var m domain.Manifest
		flight.Ship, m = o.Build(p.Ship.ID, NewVoyageID())
		logbook.Info("charter", "%s flying to %s", o.Callsign, o.StationID)
		res := flight.Dock(ctx, Plan{StationID: o.StationID, Manifest: m, Attempt: 1, Mayday: o.Mayday})
		report := control.Flight{OrderID: o.ID, State: "done", Outcome: res.Outcome, TraceID: res.Span.TraceID().String()}
		for _, r := range res.Clearance.DenialReasons {
			report.Reasons = append(report.Reasons, string(r))
		}
		p.Link.SetFlight(report)
		if res.Outcome == OutcomeLanded {
			if err := flight.Stay(ctx, res, m, func(ctx context.Context) { flight.Turnaround(ctx, res, m) }); err != nil {
				slog.Error("departure failed", "error", err)
			}
		}
		idle()
	}
}

// Cryogenics is listed twice to make it twice as common.
var cargoTypes = append([]domain.Cargo{{Name: "cryogenics", Hazard: 1}}, domain.Cargoes...)

func (p *Pilot) randomManifest() domain.Manifest {
	c := cargoTypes[rand.IntN(len(cargoTypes))]
	return domain.Manifest{
		VoyageID: NewVoyageID(), CargoType: c.Name, HazardClass: c.Hazard,
		CargoMassT: float64(int(p.Ship.CargoCapacityT * (0.2 + 0.8*rand.Float64()))),
		Passengers: rand.IntN(p.Ship.PassengerCapacity + 1),
	}
}

// randomStation mostly picks stations that would accept the ship, with the odd chancer.
func (p *Pilot) randomStation() string {
	var friendly, all []string
	for _, st := range p.Universe.Stations {
		if st.ScenarioOnly {
			continue
		}
		all = append(all, st.ID)
		if domain.CheckAlliance(p.Ship, st).Passed {
			friendly = append(friendly, st.ID)
		}
	}
	if len(friendly) == 0 || rand.IntN(10) == 0 {
		friendly = all
	}
	return friendly[rand.IntN(len(friendly))]
}

func errorType(err error) string {
	var se *api.StatusError
	switch {
	case errors.As(err, &se) && se.Code != "":
		return se.Code
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, errNoReply):
		return "no_reply"
	}
	return "request_failed"
}

func denialReason(reasons []domain.Reason) string {
	if len(reasons) == 0 {
		return ""
	}
	return string(reasons[0])
}
