// Command spaceport runs the port authority, a station or a ship.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/authority"
	"spaceport/internal/domain"
	"spaceport/internal/ship"
	"spaceport/internal/station"
	"spaceport/internal/telemetry"
)

var version = "dev"

const usage = "usage: spaceport authority | station -id ID | ship -id ID [-station ID ...] | healthcheck"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "spaceport:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, role string, args []string) error {
	if role == "healthcheck" {
		return healthcheck()
	}
	scale := 1.0
	if v := os.Getenv("SPACEPORT_TIME_SCALE"); v != "" {
		var err error
		if scale, err = strconv.ParseFloat(v, 64); err != nil {
			return fmt.Errorf("SPACEPORT_TIME_SCALE: %w", err)
		}
	}
	u, err := domain.LoadUniverse(env("SPACEPORT_UNIVERSE", "/etc/spaceport/universe.yaml"), scale)
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet(role, flag.ContinueOnError)
	id := fs.String("id", "", "entry in universe.yaml")
	switch role {
	case "authority":
		if err := fs.Parse(args); err != nil {
			return err
		}
		return withTelemetry(ctx, "port-authority", "port-authority", func() error {
			s, err := authority.NewServer(u, api.NewClient(2*time.Second))
			if err != nil {
				return err
			}
			return serve(ctx, s.Handler())
		})
	case "station":
		if err := fs.Parse(args); err != nil {
			return err
		}
		st, ok := u.Station(*id)
		if !ok {
			return fmt.Errorf("unknown station %q", *id)
		}
		return withTelemetry(ctx, "station", st.ID, func() error {
			s, err := station.NewServer(st, u.Timings.Approach.Min)
			if err != nil {
				return err
			}
			go s.Ledger.Run(ctx, 200*time.Millisecond)
			return serve(ctx, s.Handler())
		})
	case "ship":
		return runShip(ctx, u, fs, id, args)
	}
	return errors.New(usage)
}

func runShip(ctx context.Context, u *domain.Universe, fs *flag.FlagSet, id *string, args []string) error {
	stationID := fs.String("station", "", "dock once at this station, then exit")
	cargo := fs.String("cargo", "foodstuffs", "cargo type (one-shot)")
	cargoMass := fs.Float64("cargo-mass", 10, "cargo mass in tonnes (one-shot)")
	hazard := fs.Int("hazard", 0, "hazard class (one-shot)")
	passengers := fs.Int("passengers", 2, "passengers (one-shot)")
	approach := fs.Duration("approach", 2*time.Second, "approach time (one-shot)")
	stay := fs.Duration("stay", time.Second, "time docked (one-shot)")
	bay := fs.String("bay", "", "land at this bay instead of the assigned one (one-shot)")
	expect := fs.String("expect", "", "exit 1 unless the outcome matches (one-shot)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, ok := u.Ship(*id)
	if !ok {
		return fmt.Errorf("unknown ship %q", *id)
	}
	return withTelemetry(ctx, "ship", s.ID, func() error {
		p := &ship.Pilot{Ship: s, Universe: u, AuthorityURL: env("SPACEPORT_AUTHORITY_URL", "http://port-authority:8080"),
			Client: api.NewClient(5 * time.Second), Sleep: ship.Sleep}
		if *stationID == "" {
			p.Fly(ctx)
			return nil
		}
		m := domain.Manifest{VoyageID: ship.NewVoyageID(), CargoType: *cargo, CargoMassT: *cargoMass, HazardClass: *hazard, Passengers: *passengers}
		res := p.Dock(ctx, ship.Plan{StationID: *stationID, Manifest: m, Attempt: 1, Approach: *approach, BayID: *bay})
		fmt.Printf("%s -> %s: %s %v trace=%s\n", s.Name, *stationID, res.Outcome, res.Clearance.DenialReasons, res.Span.TraceID())
		if res.Outcome == ship.OutcomeLanded {
			if err := p.Stay(ctx, res, m, *stay); err != nil {
				return err
			}
		}
		if *expect != "" && *expect != res.Outcome {
			return fmt.Errorf("expected outcome %q, got %q", *expect, res.Outcome)
		}
		return nil
	})
}

func withTelemetry(ctx context.Context, service, instance string, fn func() error) error {
	shutdown, err := telemetry.Setup(ctx, service, instance, version)
	if err != nil {
		return err
	}
	runErr := fn()
	flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(flush); err != nil {
		fmt.Fprintln(os.Stderr, "telemetry flush:", err)
	}
	return runErr
}

func serve(ctx context.Context, h http.Handler) error {
	srv := &http.Server{Addr: ":8080", Handler: h, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done <- srv.Shutdown(c)
	}()
	slog.Info("listening", "address", srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-done
}

func healthcheck() error {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get("http://localhost:8080/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New(resp.Status)
	}
	return nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
