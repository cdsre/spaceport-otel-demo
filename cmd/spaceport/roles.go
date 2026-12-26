package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/authority"
	"spaceport/internal/control"
	"spaceport/internal/customs"
	"spaceport/internal/domain"
	"spaceport/internal/station"
)

func runAuthority(ctx context.Context, u *domain.Universe, _ []string) error {
	return withTelemetry(ctx, "port-authority", "port-authority", func() error {
		s, err := authority.NewServer(u, api.NewClient(2*time.Second, nil))
		if err != nil {
			return err
		}
		return serve(ctx, newServer(publicAddr, s.Handler()))
	})
}

func runCustoms(ctx context.Context, u *domain.Universe, _ []string) error {
	return withTelemetry(ctx, "customs", "customs", func() error {
		s := customs.NewServer(u)
		link := control.NewLink(controlURL(), control.Status{ID: control.CustomsID, Role: "customs", Name: "Customs"}, nil)
		s.Conditions = link.Directives
		go link.Run(ctx)
		return serve(ctx, newServer(publicAddr, s.Handler()))
	})
}

func runTrafficControl(ctx context.Context, u *domain.Universe, _ []string) error {
	s := control.NewServer(u, env("ASPIRE_PUBLIC_URL", "http://localhost:28888"))
	public := newServer(publicAddr, s.Public())
	public.ReadTimeout, public.WriteTimeout = 10*time.Second, 10*time.Second

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, 2)
	go func() { errs <- serve(ctx, newServer(internalAddr, s.Internal())) }()
	go func() { errs <- serve(ctx, public) }()
	err := <-errs
	cancel()
	return errors.Join(err, <-errs)
}

func runStation(ctx context.Context, u *domain.Universe, args []string) error {
	fs := flag.NewFlagSet("station", flag.ContinueOnError)
	id := fs.String("id", "", "station in universe.yaml")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, ok := u.Station(*id)
	if !ok {
		return fmt.Errorf("unknown station %q", *id)
	}
	return withTelemetry(ctx, "station", st.ID, func() error {
		s, err := station.NewServer(st, u.Timings)
		if err != nil {
			return err
		}
		go s.Ledger.Run(ctx, 200*time.Millisecond)
		s.Customs, s.CustomsURL = api.NewClient(2*time.Minute, nil), env("SPACEPORT_CUSTOMS_URL", "http://customs:8080")
		link := control.NewLink(controlURL(), s.Status(), s.Status)
		s.Conditions = link.Directives
		go link.Run(ctx)
		return serve(ctx, newServer(publicAddr, s.Handler()))
	})
}

func controlURL() string { return env("SPACEPORT_CONTROL_URL", "http://traffic-control"+internalAddr) }

// sendControl sends a demo control to traffic control. It runs inside that container.
func sendControl(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return errors.New(usage)
	}
	var out struct {
		Message string `json:"message"`
	}
	err := api.Post(ctx, &http.Client{Timeout: 3 * time.Second}, "http://localhost"+internalAddr, "",
		"/control/"+url.PathEscape(args[0])+"/"+url.PathEscape(args[1]), struct{}{}, &out)
	var se *api.StatusError
	if errors.As(err, &se) {
		return errors.New(se.Message)
	}
	if err != nil {
		return err
	}
	fmt.Println(out.Message)
	return nil
}
