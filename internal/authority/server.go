// Package authority runs the Port Authority: it applies alliance policy and asks stations for bays.
package authority

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"

	"spaceport/internal/api"
	"spaceport/internal/domain"
	"spaceport/internal/logbook"
	"spaceport/internal/telemetry"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

var requestID = regexp.MustCompile(`^[A-Za-z0-9]{8,40}$`)

type Server struct {
	universe  *domain.Universe
	client    *http.Client
	decisions metric.Int64Counter
}

func NewServer(u *domain.Universe, client *http.Client) (*Server, error) {
	c, err := telemetry.Meter().Int64Counter("spacedemo.clearance.decisions",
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
	// Derived from the request, so a resend gets the clearance it already has.
	req.ClearanceID = "clr-" + req.RequestID
	if !requestID.MatchString(req.RequestID) {
		fail(http.StatusBadRequest, "invalid_request", "request_id must be 8-40 letters or numbers")
		return
	}
	span.SetAttributes(telemetry.Ship(req.Ship)...)
	span.SetAttributes(telemetry.Manifest(req.Ship, req.Manifest)...)
	span.SetAttributes(telemetry.ClearanceID.String(req.ClearanceID), telemetry.AttemptNumber.Int(req.Attempt), telemetry.Mayday.Bool(req.Mayday),
		attribute.String("spacedemo.station.id", req.StationID))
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
	if !alliance.Passed && req.Mayday {
		span.SetAttributes(telemetry.AllianceOverride.Bool(true))
	}
	if alliance.Passed || req.Mayday {
		resp = api.ClearanceResponse{}
		if err := api.Post(ctx, s.client, st.URL, "/reservations", "/reservations", req, &resp); err != nil && !api.WasDenied(err, resp) {
			var answered *api.StatusError
			if errors.As(err, &answered) {
				fail(answered.Status, answered.Code, answered.Message)
				return
			}
			span.SetStatus(codes.Error, "station did not answer")
			slog.ErrorContext(ctx, "station did not answer", "spacedemo.station.id", st.ID, "error", err)
			span.SetAttributes(telemetry.Docking("failed", "station_unreachable", st.Name+" did not answer")...)
			span.SetAttributes(attribute.String("error.type", "station_unreachable"))
			api.Write(w, http.StatusBadGateway, api.ErrorResponse{
				Code: "station_unreachable", Message: st.Name + " did not answer", Docking: "failed"})
			return
		}
	}
	resp.StationURL = st.URL
	resp.Checks = append([]domain.Check{alliance}, resp.Checks...)

	span.SetAttributes(telemetry.Decision.String(resp.Decision), telemetry.Replayed.Bool(resp.Replayed))
	if b := resp.Bumped; b != nil {
		span.SetAttributes(telemetry.BumpedClearance.String(b.ClearanceID), telemetry.BumpedShip.String(b.ShipID))
	}
	logbook.Info("clearance", "%s to %s: %s %v", req.Ship.Name, st.Name, resp.Decision, resp.DenialReasons)
	span.SetAttributes(telemetry.Checks(resp.Checks)...)
	span.SetAttributes(telemetry.Denial(resp.DenialReasons, resp.Retryable)...)
	if resp.Decision == api.Denied && len(resp.DenialReasons) > 0 {
		span.SetAttributes(telemetry.Docking("denied", string(resp.DenialReasons[0]), domain.Explain(resp.DenialReasons, resp.Checks))...)
	} else if resp.Bay != nil {
		span.SetAttributes(telemetry.Docking("cleared", "", "Cleared to land at bay "+resp.Bay.ID)...)
	}
	labels := []attribute.KeyValue{attribute.String("spacedemo.station.id", st.ID), telemetry.Decision.String(resp.Decision)}
	if resp.Bay != nil {
		span.SetAttributes(telemetry.Bay(*resp.Bay)...)
		span.SetAttributes(telemetry.TTL.Float64(resp.TTLSeconds))
	}
	if len(resp.DenialReasons) > 0 {
		labels = append(labels, telemetry.DenialReason.String(string(resp.DenialReasons[0])))
	}
	if resp.Replayed {
		api.Write(w, http.StatusOK, resp)
		return
	}
	s.decisions.Add(ctx, 1, metric.WithAttributes(labels...))
	if resp.Decision == api.Denied {
		api.WriteDenial(w, resp)
		return
	}
	api.Write(w, http.StatusOK, resp)
}
