// Package ship flies one ship: it requests clearance, approaches, lands and departs.
package ship

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/domain"
	"spaceport/internal/telemetry"

	crand "crypto/rand"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	OutcomeLanded  = "landed"
	OutcomeDenied  = "denied"
	OutcomeExpired = "expired"
	OutcomeRefused = "refused"
	OutcomeFailed  = "failed"

	maxAttempts = 3
)

type Pilot struct {
	Ship         domain.Ship
	Universe     *domain.Universe
	AuthorityURL string
	Client       *http.Client
	Sleep        func(context.Context, time.Duration) error
}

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
	StationID string
	Manifest  domain.Manifest
	Attempt   int
	Approach  time.Duration // 0 lets the navigation computer decide
	BayID     string        // overrides the assigned bay when set
	Previous  trace.SpanContext
}

type Result struct {
	Outcome    string
	Clearance  api.ClearanceResponse
	Span       trace.SpanContext
	RetryAfter time.Duration
	Retryable  bool
}

func NewVoyageID() string { return "voy-" + crand.Text()[:12] }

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
	span.SetAttributes(telemetry.AttemptNumber.Int(plan.Attempt), attribute.String("spaceport.station.id", plan.StationID))
	if st, ok := p.Universe.Station(plan.StationID); ok {
		span.SetAttributes(telemetry.Station(st)...)
	}

	res := Result{Span: span.SpanContext()}
	finish := func(outcome string) Result {
		res.Outcome = outcome
		span.SetAttributes(telemetry.Outcome.String(outcome), telemetry.DockDuration.Float64(time.Since(started).Seconds()))
		return res
	}
	fail := func(kind string, err error) Result {
		span.SetAttributes(attribute.String("error.type", kind))
		span.SetStatus(codes.Error, err.Error())
		slog.ErrorContext(ctx, "docking failed", "error", err)
		return finish(OutcomeFailed)
	}

	clr := &res.Clearance
	err := api.Post(ctx, p.Client, p.AuthorityURL, "/clearances", "/clearances",
		api.ClearanceRequest{StationID: plan.StationID, Attempt: plan.Attempt, Ship: p.Ship, Manifest: plan.Manifest}, clr)
	if err != nil {
		return fail(errorType(err), err)
	}
	span.SetAttributes(telemetry.ClearanceID.String(clr.ClearanceID), telemetry.Decision.String(clr.Decision))
	if clr.Decision != api.Granted || clr.Bay == nil {
		span.SetAttributes(telemetry.Denial(clr.DenialReasons, clr.Retryable)...)
		res.Retryable, res.RetryAfter = clr.Retryable, time.Duration(clr.RetryAfterSeconds*float64(time.Second))
		return finish(OutcomeDenied)
	}
	span.SetAttributes(telemetry.Bay(*clr.Bay)...)
	span.SetAttributes(telemetry.TTL.Float64(clr.TTLSeconds))

	flown, corrections, err := p.approach(ctx, plan, *clr)
	span.SetAttributes(telemetry.ApproachDuration.Float64(flown.Seconds()), telemetry.Corrections.Int(corrections))
	if err != nil {
		return fail("cancelled", err)
	}

	bay := clr.Bay.ID
	if plan.BayID != "" {
		bay = plan.BayID
	}
	var landing api.StatusResponse
	err = api.Post(ctx, p.Client, clr.StationURL, "/reservations/{id}/landing", "/reservations/"+clr.ClearanceID+"/landing",
		api.LandingRequest{ShipID: p.Ship.ID, BayID: bay}, &landing)
	var se *api.StatusError
	switch {
	case err == nil:
		span.SetAttributes(telemetry.LandingResult.String(landing.Status), telemetry.Remaining.Float64(landing.RemainingSeconds))
		return finish(OutcomeLanded)
	case errors.As(err, &se) && se.Status == http.StatusGone:
		span.SetAttributes(telemetry.LandingResult.String(se.Code))
		res.Retryable = true
		return finish(OutcomeExpired)
	case errors.As(err, &se) && se.Status == http.StatusConflict:
		span.SetAttributes(telemetry.LandingResult.String(se.Code))
		return finish(OutcomeRefused)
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
		attribute.String("spaceport.station.id", clr.StationID))
	start := time.Now()
	err := p.Sleep(ctx, planned)
	flown := time.Since(start)
	span.SetAttributes(telemetry.ApproachDuration.Float64(flown.Seconds()), telemetry.Corrections.Int(corrections))
	return flown, corrections, err
}

// navigate holds the demo's planted fault: one firmware version flies badly with one cargo type.
func navigate(s domain.Ship, m domain.Manifest, t domain.Timings) (time.Duration, int) {
	if s.NavFirmware == "4.2.0" && m.CargoType == "cryogenics" {
		return pick(t.SlowApproach), 14 + rand.IntN(9)
	}
	return pick(t.Approach), 1 + rand.IntN(4)
}

func pick(r domain.Range) time.Duration {
	if r.Max <= r.Min {
		return r.Min
	}
	return r.Min + rand.N(r.Max-r.Min)
}

// Depart frees the bay in a trace linked to the docking.
func (p *Pilot) Depart(ctx context.Context, docked Result, m domain.Manifest) error {
	clr := docked.Clearance
	ctx, span := telemetry.Tracer().Start(ctx, "depart", trace.WithNewRoot(), trace.WithLinks(trace.Link{SpanContext: docked.Span}))
	defer span.End()
	span.SetAttributes(telemetry.Ship(p.Ship)...)
	span.SetAttributes(telemetry.Manifest(p.Ship, m)...)
	if st, ok := p.Universe.Station(clr.StationID); ok {
		span.SetAttributes(telemetry.Station(st)...)
	}
	span.SetAttributes(telemetry.ClearanceID.String(clr.ClearanceID))
	var out api.StatusResponse
	err := api.Post(ctx, p.Client, clr.StationURL, "/reservations/{id}/departure", "/reservations/"+clr.ClearanceID+"/departure",
		api.DepartureRequest{ShipID: p.Ship.ID}, &out)
	if err != nil {
		span.SetAttributes(attribute.String("error.type", errorType(err)))
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	span.SetAttributes(telemetry.DepartureResult.String(out.Status))
	return nil
}

// Stay waits at the bay, then departs even if ctx ends, so the bay is always freed.
func (p *Pilot) Stay(ctx context.Context, docked Result, m domain.Manifest, d time.Duration) error {
	_ = p.Sleep(ctx, d)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return p.Depart(ctx, docked, m)
}

// Fly makes voyages until ctx ends.
func (p *Pilot) Fly(ctx context.Context) {
	for p.Sleep(ctx, pick(p.Universe.Timings.Transit)) == nil {
		p.voyage(ctx)
	}
}

func (p *Pilot) voyage(ctx context.Context) {
	m, station := p.randomManifest(), p.randomStation()
	var previous trace.SpanContext
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res := p.Dock(ctx, Plan{StationID: station, Manifest: m, Attempt: attempt, Previous: previous})
		if res.Outcome == OutcomeLanded {
			if err := p.Stay(ctx, res, m, pick(p.Universe.Timings.Docked)); err != nil {
				slog.Error("departure failed", "error", err)
			}
			return
		}
		if !res.Retryable || p.Sleep(ctx, res.RetryAfter) != nil {
			return
		}
		previous = res.Span
	}
}

var cargoTypes = []struct {
	name   string
	hazard int
}{{"cryogenics", 1}, {"cryogenics", 1}, {"foodstuffs", 0}, {"machinery", 0}, {"medical", 1}, {"ore", 0}, {"reactor-fuel", 3}}

func (p *Pilot) randomManifest() domain.Manifest {
	c := cargoTypes[rand.IntN(len(cargoTypes))]
	return domain.Manifest{
		VoyageID: NewVoyageID(), CargoType: c.name, HazardClass: c.hazard,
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
	}
	return "request_failed"
}
