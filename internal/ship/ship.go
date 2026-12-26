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

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const maxAttempts = 3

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

// docking is one attempt to dock, recorded on one span.
type docking struct {
	*Pilot
	plan    Plan
	span    trace.Span
	started time.Time
	resends int
	res     Result
}

// Dock makes one docking attempt in its own trace.
func (p *Pilot) Dock(ctx context.Context, plan Plan) Result {
	opts := []trace.SpanStartOption{trace.WithNewRoot()}
	if plan.Previous.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: plan.Previous}))
	}
	started := time.Now()
	ctx, span := telemetry.Tracer().Start(ctx, "dock", opts...)
	defer span.End()
	d := &docking{Pilot: p, plan: plan, span: span, started: started, res: Result{Span: span.SpanContext()}}
	d.begin()

	if err := d.requestClearance(ctx); err != nil {
		return d.fail(ctx, errorType(err), err)
	}
	clr := d.res.Clearance
	if clr.Decision != api.Granted || clr.Bay == nil {
		return d.denied(ctx)
	}
	d.cleared()

	flown, corrections, err := p.approach(ctx, plan, clr)
	span.SetAttributes(telemetry.ApproachDuration.Float64(flown.Seconds()), telemetry.Corrections.Int(corrections))
	if err != nil {
		return d.fail(ctx, "cancelled", err)
	}
	return d.land(ctx)
}

func (d *docking) begin() {
	d.span.SetAttributes(telemetry.Ship(d.Ship)...)
	d.span.SetAttributes(telemetry.Manifest(d.Ship, d.plan.Manifest)...)
	d.span.SetAttributes(telemetry.AttemptNumber.Int(d.plan.Attempt), telemetry.Mayday.Bool(d.plan.Mayday),
		telemetry.StationID.String(d.plan.StationID))
	if d.Weather != nil {
		d.span.SetAttributes(telemetry.Weather.String(d.Weather()))
	}
	if st, ok := d.Universe.Station(d.plan.StationID); ok {
		d.span.SetAttributes(telemetry.Station(st)...)
	}
	d.phase("requesting", d.plan.StationID, 0, func(s *control.Status) {
		s.Mayday, s.BayID, s.ExpiresAt, s.TraceID = d.plan.Mayday, "", nil, d.res.Span.TraceID().String()
	})
}

// requestClearance fills in the clearance. A denial is an answer, not an error.
func (d *docking) requestClearance(ctx context.Context) error {
	logbook.Info("comms", "requesting clearance at %s", d.plan.StationID)
	req := api.ClearanceRequest{RequestID: crand.Text(), StationID: d.plan.StationID, Attempt: d.plan.Attempt,
		Ship: d.Ship, Manifest: d.plan.Manifest, Mayday: d.plan.Mayday}
	clr := &d.res.Clearance
	n, err := api.PostRetry(ctx, d.Client, d.AuthorityURL, "/clearances", "/clearances", req, clr)
	d.resends += n
	if err != nil && !api.WasDenied(err, *clr) {
		return err
	}
	if d.plan.Echo && err == nil {
		d.echo(ctx, req)
	}
	d.span.SetAttributes(telemetry.ClearanceID.String(clr.ClearanceID), telemetry.Decision.String(clr.Decision))
	return nil
}

// echo repeats a request that was already granted.
func (d *docking) echo(ctx context.Context, req api.ClearanceRequest) {
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_ = api.Post(ctx, d.Client, d.AuthorityURL, "/clearances", "/clearances", req, &api.ClearanceResponse{})
		})
	}
	wg.Wait()
}

func (d *docking) denied(ctx context.Context) Result {
	clr := d.res.Clearance
	logbook.Info("comms", "clearance denied by %s", d.plan.StationID)
	d.span.SetAttributes(telemetry.Denial(clr.DenialReasons, clr.Retryable)...)
	d.res.Retryable, d.res.RetryAfter = clr.Retryable, time.Duration(clr.RetryAfterSeconds*float64(time.Second))
	return d.finish(ctx, domain.DockingDenied, denialReason(clr.DenialReasons), domain.Explain(clr.DenialReasons, clr.Checks))
}

func (d *docking) cleared() {
	clr := d.res.Clearance
	logbook.Info("comms", "cleared for bay %s", clr.Bay.ID)
	d.span.SetAttributes(telemetry.Bay(*clr.Bay)...)
	d.span.SetAttributes(telemetry.TTL.Float64(clr.TTLSeconds))
	if b := clr.Bumped; b != nil {
		d.span.SetAttributes(telemetry.BumpedClearance.String(b.ClearanceID), telemetry.BumpedShip.String(b.ShipID))
	}
}

func (d *docking) land(ctx context.Context) Result {
	clr := d.res.Clearance
	bay := clr.Bay.ID
	if d.plan.BayID != "" {
		bay = d.plan.BayID
	}
	d.phase("landing", d.plan.StationID, 0, nil)
	var landing api.StatusResponse
	n, err := api.PostRetry(ctx, d.Client, clr.StationURL, "/reservations/{id}/landing", "/reservations/"+clr.ClearanceID+"/landing",
		api.LandingRequest{ShipID: d.Ship.ID, BayID: bay, TouchdownMassT: d.touchdownMassT()}, &landing)
	d.resends += n
	if err == nil {
		logbook.Info("helm", "landed at bay %s", bay)
		d.span.SetAttributes(telemetry.LandingResult.String(landing.Status), telemetry.Remaining.Float64(landing.RemainingSeconds))
		return d.finish(ctx, domain.DockingLanded, "", fmt.Sprintf("Landed at bay %s with %.1f s to spare", bay, landing.RemainingSeconds))
	}

	var se *api.StatusError
	if !errors.As(err, &se) {
		// The station may have recorded the landing, so give the bay back.
		_ = d.Depart(context.WithoutCancel(ctx), d.res, d.plan.Manifest)
		return d.fail(ctx, errorType(err), err)
	}
	if se.RemainingSeconds != nil {
		d.span.SetAttributes(telemetry.Remaining.Float64(*se.RemainingSeconds))
	}
	if se.Status != http.StatusGone && se.Status != http.StatusConflict {
		return d.fail(ctx, errorType(err), err)
	}
	d.res.Retryable = se.Status == http.StatusGone
	if d.res.Retryable {
		logbook.Warn("helm", "landing refused at bay %s, going around", bay)
	} else {
		logbook.Warn("helm", "landing refused at bay %s", bay)
	}
	d.span.SetAttributes(telemetry.LandingResult.String(se.Code))
	return d.finish(ctx, se.Docking, se.Code, se.Message)
}

// touchdownMassT is the real mass of the ship, which can differ from its manifest.
func (d *docking) touchdownMassT() float64 {
	mass := domain.GrossMassT(d.Ship, d.plan.Manifest) * (0.997 + 0.006*rand.Float64())
	if d.plan.HiddenCargo {
		mass *= 1.15 + 0.15*rand.Float64()
	}
	return mass
}

func (d *docking) finish(ctx context.Context, status, reason, description string) Result {
	d.res.Outcome = status
	if status != domain.DockingLanded {
		// The ship did not do what it set out to, whoever was at fault.
		d.span.SetStatus(codes.Error, description)
		d.span.SetAttributes(telemetry.ErrorType.String(reason))
	}
	if status != domain.DockingLanded && status != domain.DockingFailed {
		// Logged inside the span so the reason appears on the trace's timeline.
		slog.WarnContext(ctx, description, string(telemetry.DockingStatus), status, string(telemetry.DockingReason), reason)
	}
	d.span.SetAttributes(telemetry.Docking(status, reason, description)...)
	d.span.SetAttributes(telemetry.Resends.Int(d.resends), telemetry.DockingDuration.Float64(time.Since(d.started).Seconds()))
	d.Link.Update(func(s *control.Status) { s.LastOutcome, s.ExpiresAt = status, nil })
	return d.res
}

func (d *docking) fail(ctx context.Context, kind string, err error) Result {
	slog.ErrorContext(ctx, "docking failed", "error", err)
	description := err.Error()
	var se *api.StatusError
	if errors.As(err, &se) && se.Message != "" {
		description = se.Message
	}
	return d.finish(ctx, domain.DockingFailed, kind, description)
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
		telemetry.StationID.String(clr.StationID))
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
	if s.NavFirmware == domain.FaultyFirmware && m.CargoType == domain.Cryogenics {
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
		span.SetAttributes(telemetry.ErrorType.String(errorType(err)))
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
		span.SetAttributes(telemetry.ErrorType.String(errorType(err)))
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
		if res.Outcome == domain.DockingLanded {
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
		if res.Outcome == domain.DockingLanded {
			if err := flight.Stay(ctx, res, m, func(ctx context.Context) { flight.Turnaround(ctx, res, m) }); err != nil {
				slog.Error("departure failed", "error", err)
			}
		}
		idle()
	}
}

// Cryogenics is listed twice to make it twice as common.
var cargoTypes = append([]domain.Cargo{{Name: domain.Cryogenics, Hazard: 1}}, domain.Cargoes...)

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
