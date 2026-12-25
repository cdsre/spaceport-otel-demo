// Package authority runs the Port Authority: it applies alliance policy and asks stations for bays.
package authority

import (
	"crypto/rand"
	"log/slog"
	"net/http"

	"spaceport/internal/api"
	"spaceport/internal/domain"
	"spaceport/internal/telemetry"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type Server struct {
	universe  *domain.Universe
	client    *http.Client
	decisions metric.Int64Counter
}

func NewServer(u *domain.Universe, client *http.Client) (*Server, error) {
	c, err := telemetry.Meter().Int64Counter("spaceport.clearance.decisions",
		metric.WithUnit("{clearance}"), metric.WithDescription("Clearance requests decided"))
	return &Server{universe: u, client: client, decisions: c}, err
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /clearances", s.clear)
	return api.Handler(mux)
}

func (s *Server) clear(w http.ResponseWriter, r *http.Request) {
	ctx, span := r.Context(), trace.SpanFromContext(r.Context())
	fail := func(status int, code, msg string) {
		span.SetAttributes(attribute.String("error.type", code))
		api.WriteError(w, status, code, msg)
	}
	var req api.ClearanceRequest
	if err := api.Read(w, r, &req); err != nil {
		fail(http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	req.ClearanceID = "clr-" + rand.Text()[:12]
	span.SetAttributes(telemetry.Ship(req.Ship)...)
	span.SetAttributes(telemetry.Manifest(req.Ship, req.Manifest)...)
	span.SetAttributes(telemetry.ClearanceID.String(req.ClearanceID), telemetry.AttemptNumber.Int(req.Attempt),
		attribute.String("spaceport.station.id", req.StationID))
	if err := domain.Validate(req.Ship, req.Manifest); err != nil {
		fail(http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	st, ok := s.universe.Station(req.StationID)
	if !ok {
		fail(http.StatusNotFound, "unknown_station", req.StationID)
		return
	}
	span.SetAttributes(telemetry.Station(st)...)

	alliance := domain.CheckAlliance(req.Ship, st)
	resp := api.ClearanceResponse{ClearanceID: req.ClearanceID, StationID: st.ID, Decision: api.Denied,
		DenialReasons: []domain.Reason{domain.ReasonAlliance}}
	if alliance.Passed {
		resp = api.ClearanceResponse{}
		if err := api.Post(ctx, s.client, st.URL, "/reservations", "/reservations", req, &resp); err != nil {
			span.SetStatus(codes.Error, "station did not answer")
			slog.ErrorContext(ctx, "station did not answer", "spaceport.station.id", st.ID, "error", err)
			fail(http.StatusBadGateway, "station_unreachable", st.Name+" did not answer")
			return
		}
	}
	resp.StationURL = st.URL
	resp.Checks = append([]domain.Check{alliance}, resp.Checks...)

	span.SetAttributes(telemetry.Decision.String(resp.Decision))
	span.SetAttributes(telemetry.Checks(resp.Checks)...)
	span.SetAttributes(telemetry.Denial(resp.DenialReasons, resp.Retryable)...)
	labels := []attribute.KeyValue{attribute.String("spaceport.station.id", st.ID), telemetry.Decision.String(resp.Decision)}
	if resp.Bay != nil {
		span.SetAttributes(telemetry.Bay(*resp.Bay)...)
		span.SetAttributes(telemetry.TTL.Float64(resp.TTLSeconds))
	}
	if len(resp.DenialReasons) > 0 {
		labels = append(labels, telemetry.DenialReason.String(string(resp.DenialReasons[0])))
	}
	s.decisions.Add(ctx, 1, metric.WithAttributes(labels...))
	api.Write(w, http.StatusOK, resp)
}
