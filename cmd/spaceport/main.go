// Command spaceport runs any part of the demo: the port authority, customs, traffic control, a station or a ship.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"spaceport/internal/domain"
	"spaceport/internal/telemetry"
)

var version = "dev"

const usage = "usage: spaceport authority | customs | traffic-control | station -id ID | ship -id ID [-station ID ...] | control TOPIC ACTION | healthcheck"

const (
	publicAddr   = ":8080"
	internalAddr = ":8081"
)

// roles are the long-running parts of the demo, plus one-shot ships.
var roles = map[string]func(context.Context, *domain.Universe, []string) error{
	"authority":       runAuthority,
	"customs":         runCustoms,
	"traffic-control": runTrafficControl,
	"station":         runStation,
	"ship":            runShip,
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "spaceport:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	role, args := args[0], args[1:]
	switch role {
	case "healthcheck":
		return healthcheck(ctx)
	case "control":
		return sendControl(ctx, args)
	}
	start, ok := roles[role]
	if !ok {
		return fmt.Errorf("unknown command %q\n%s", role, usage)
	}
	u, err := loadUniverse()
	if err != nil {
		return err
	}
	return start(ctx, u, args)
}

func loadUniverse() (*domain.Universe, error) {
	scale, err := strconv.ParseFloat(env("SPACEPORT_TIME_SCALE", "1"), 64)
	if err != nil {
		return nil, fmt.Errorf("SPACEPORT_TIME_SCALE: %w", err)
	}
	return domain.LoadUniverse(env("SPACEPORT_UNIVERSE", "/etc/spaceport/universe.yaml"), scale)
}

func withTelemetry(ctx context.Context, service, instance string, fn func() error) error {
	shutdown, err := telemetry.Setup(ctx, service, instance, version)
	if err != nil {
		return err
	}
	runErr := fn()
	flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := shutdown(flush); err != nil {
		fmt.Fprintln(os.Stderr, "telemetry flush:", err)
	}
	return runErr
}

func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
}

// serve runs srv until ctx ends, then lets open requests finish.
func serve(ctx context.Context, srv *http.Server) error {
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		done <- srv.Shutdown(c)
	}()
	slog.Info("listening", "address", srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-done
}

func healthcheck(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+publicAddr+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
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
