// Package customs inspects docked ships for every station, with a limited number of inspectors.
package customs

import (
	"net/http"
	"sync/atomic"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/domain"
	"spaceport/internal/logbook"
	"spaceport/internal/telemetry"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type Server struct {
	duration   domain.Range
	inspectors chan struct{}
	waiting    atomic.Int64
}

func NewServer(inspectors int, duration domain.Range) *Server {
	return &Server{duration: duration, inspectors: make(chan struct{}, inspectors)}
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
		attribute.String("spaceport.station.id", req.StationID),
		attribute.Int("spaceport.customs.inspectors", cap(s.inspectors)),
		telemetry.CustomsQueueAhead.Int64(s.waiting.Load()))

	arrived := time.Now()
	s.waiting.Add(1)
	select {
	case s.inspectors <- struct{}{}:
		s.waiting.Add(-1)
	case <-r.Context().Done():
		s.waiting.Add(-1)
		return
	}
	defer func() { <-s.inspectors }()
	queued := time.Since(arrived)

	d := s.duration.Pick()
	if req.Manifest.HazardClass >= 2 {
		d *= 2
	}
	logbook.Info("customs", "inspecting %s, %.0f t declared", req.Ship.Name, req.Manifest.CargoMassT)
	select {
	case <-r.Context().Done():
		return
	case <-time.After(d):
	}
	span.SetAttributes(telemetry.CustomsQueueTime.Float64(queued.Seconds()), telemetry.InspectionTime.Float64(d.Seconds()),
		telemetry.CustomsResult.String("cleared"))
	logbook.Info("customs", "%s cleared", req.Ship.Name)
	api.Write(w, http.StatusOK, api.ServiceResponse{Result: "cleared", QueuedSeconds: queued.Seconds()})
}
