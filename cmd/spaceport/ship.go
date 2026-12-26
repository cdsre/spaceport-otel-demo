package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/control"
	"spaceport/internal/domain"
	"spaceport/internal/ship"
)

// oneShot describes a single docking, used by the scenarios.
type oneShot struct {
	plan     ship.Plan
	stay     time.Duration
	services bool
	expect   string
}

func runShip(ctx context.Context, u *domain.Universe, args []string) error {
	var o oneShot
	m := &o.plan.Manifest
	fs := flag.NewFlagSet("ship", flag.ContinueOnError)
	id := fs.String("id", "", "ship in universe.yaml")
	storm := fs.Bool("storm", false, "fly through a solar storm")
	fs.StringVar(&o.plan.StationID, "station", "", "dock once at this station, then exit. The flags below apply only with it")
	fs.StringVar(&m.CargoType, "cargo", "foodstuffs", "cargo type")
	fs.Float64Var(&m.CargoMassT, "cargo-mass", 10, "cargo mass in tonnes")
	fs.IntVar(&m.HazardClass, "hazard", 0, "hazard class")
	fs.IntVar(&m.Passengers, "passengers", 2, "passengers")
	fs.DurationVar(&o.plan.Approach, "approach", 2*time.Second, "approach time")
	fs.StringVar(&o.plan.BayID, "bay", "", "land at this bay instead of the assigned one")
	fs.BoolVar(&o.plan.Mayday, "mayday", false, "declare an emergency")
	fs.DurationVar(&o.stay, "stay", time.Second, "time docked")
	fs.BoolVar(&o.services, "services", false, "refuel and clear customs instead of just waiting")
	fs.StringVar(&o.expect, "expect", "", "exit 1 unless the outcome matches")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, ok := u.Ship(*id)
	if !ok {
		return fmt.Errorf("unknown ship %q", *id)
	}
	return withTelemetry(ctx, "ship", s.ID, func() error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		p := newPilot(u, s, *storm)
		if o.plan.StationID != "" {
			// One-shot ships appear on the map but ignore weather and incidents, so scenarios are repeatable.
			go p.Link.Send(ctx)
			return o.fly(ctx, p)
		}
		go p.Link.Run(ctx)
		if s.Charter {
			p.Charter(ctx)
		} else {
			p.Fly(ctx)
		}
		return nil
	})
}

func newPilot(u *domain.Universe, s domain.Ship, storm bool) *ship.Pilot {
	link := control.NewLink(controlURL(), control.Status{ID: s.ID, Role: "ship", Name: s.Name, Class: s.Class, Alliance: s.Alliance}, nil)
	weather := func() string {
		if storm || link.Directives().Weather == control.Storm {
			return control.Storm
		}
		return control.Clear
	}
	radio := &ship.Radio{Base: http.DefaultTransport, Storm: func() bool { return weather() == control.Storm }, Timings: u.Timings}
	return &ship.Pilot{
		Ship:         s,
		Universe:     u,
		AuthorityURL: env("SPACEPORT_AUTHORITY_URL", "http://port-authority:8080"),
		Client:       api.NewClient(5*time.Second, radio),
		Wired:        api.NewClient(2*time.Minute, nil),
		Sleep:        ship.Sleep,
		Link:         link,
		Weather:      weather,
	}
}

func (o oneShot) fly(ctx context.Context, p *ship.Pilot) error {
	o.plan.Attempt, o.plan.Manifest.VoyageID = 1, ship.NewVoyageID()
	m := o.plan.Manifest
	res := p.Dock(ctx, o.plan)
	fmt.Printf("%s -> %s: %s %v trace=%s\n", p.Ship.Name, o.plan.StationID, res.Outcome, res.Clearance.DenialReasons, res.Span.TraceID())
	if res.Outcome == domain.DockingLanded {
		err := p.Stay(ctx, res, m, func(ctx context.Context) {
			if o.services {
				p.Turnaround(ctx, res, m)
			} else {
				_ = ship.Sleep(ctx, o.stay)
			}
		})
		if err != nil {
			return err
		}
	}
	if o.expect != "" && o.expect != res.Outcome {
		return fmt.Errorf("expected outcome %q, got %q", o.expect, res.Outcome)
	}
	return nil
}
