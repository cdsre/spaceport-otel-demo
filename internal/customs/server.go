// Package customs inspects docked ships for every station, with a limited number of inspectors.
package customs

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/control"
	"spaceport/internal/domain"
	"spaceport/internal/logbook"
	"spaceport/internal/telemetry"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type Server struct {
	duration   domain.Range
	inspectors chan string // the ones free to work
	waiting    atomic.Int64
	Conditions func() control.Directives
}

func NewServer(inspectors int, duration domain.Range) *Server {
	s := &Server{duration: duration, inspectors: make(chan string, inspectors),
		Conditions: func() control.Directives { return control.Directives{} }}
	for i := range inspectors {
		s.inspectors <- fmt.Sprintf("inspector-%d", i+1)
	}
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /inspections", s.inspect)
	return api.Handler(mux)
}

func (s *Server) inspect(w http.ResponseWriter, r *http.Request) {
	span := trace.SpanFromContext(r.Context())
	var req api.InspectionRequest
	if err := api.Read(w, r, &req); err != nil {
		span.SetAttributes(attribute.String("error.type", "invalid_request"))
		api.WriteError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	span.SetAttributes(telemetry.Ship(req.Ship)...)
	span.SetAttributes(telemetry.Manifest(req.Ship, req.Manifest)...)
	span.SetAttributes(telemetry.ClearanceID.String(req.ClearanceID),
		attribute.String("spacedemo.station.id", req.StationID),
		attribute.Int("spacedemo.customs.inspectors", cap(s.inspectors)),
		telemetry.CustomsQueueAhead.Int64(s.waiting.Load()))

	arrived := time.Now()
	s.waiting.Add(1)
	var inspector string
	select {
	case inspector = <-s.inspectors:
		s.waiting.Add(-1)
	case <-r.Context().Done():
		s.waiting.Add(-1)
		return
	}
	defer func() { s.inspectors <- inspector }()
	queued := time.Since(arrived)

	d := s.inspection(inspector, req)
	logbook.Info("customs", "inspecting %s, %.0f t declared", req.Ship.Name, req.Manifest.CargoMassT)
	select {
	case <-r.Context().Done():
		return
	case <-time.After(d):
	}
	span.SetAttributes(telemetry.InspectorID.String(inspector), telemetry.CustomsQueueTime.Float64(queued.Seconds()), telemetry.InspectionTime.Float64(d.Seconds()),
		telemetry.CustomsResult.String("cleared"))
	logbook.Info("customs", "%s cleared", req.Ship.Name)
	api.Write(w, http.StatusOK, api.ServiceResponse{Result: "cleared", QueuedSeconds: queued.Seconds(),
		InspectionSeconds: d.Seconds(), Inspector: inspector})
}

// inspection is how long this inspector takes over this ship.
func (s *Server) inspection(inspector string, req api.InspectionRequest) time.Duration {
	d := s.duration.Pick()
	if req.Manifest.HazardClass >= 2 {
		d *= 2
	}
	c := s.Conditions()
	if c.LaxInspector == inspector && c.LaxAlliance == req.Ship.Alliance {
		return d / 100
	}
	if c.SlowInspector == inspector {
		d += 2 * s.duration.Max // longer than any normal inspection
	}
	return d
}
