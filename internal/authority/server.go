// Package authority runs the Port Authority: it applies alliance policy and asks stations for bays.
package authority

import (
	"context"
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
	req, st, bad := s.read(w, r, span)
	if bad != nil {
		fail(w, span, bad)
		return
	}
	alliance := domain.CheckAlliance(req.Ship, st)
	resp := api.ClearanceResponse{ClearanceID: req.ClearanceID, StationID: st.ID, Decision: api.Denied,
		DenialReasons: []domain.Reason{domain.ReasonAlliance}}
	if !alliance.Passed && req.Mayday {
		span.SetAttributes(telemetry.AllianceOverride.Bool(true))
	}
	if alliance.Passed || req.Mayday {
		resp = api.ClearanceResponse{}
		err := api.Post(ctx, s.client, st.URL, "/reservations", "/reservations", req, &resp)
		if err != nil && !api.WasDenied(err, resp) {
			stationFailed(ctx, w, span, st, err)
			return
		}
	}
	resp.StationURL = st.URL
	resp.Checks = append([]domain.Check{alliance}, resp.Checks...)
	logbook.Info("clearance", "%s to %s: %s %v", req.Ship.Name, st.Name, resp.Decision, resp.DenialReasons)
	describe(span, resp)
	if !resp.Replayed {
		s.count(ctx, resp)
	}
	if resp.Decision == api.Denied {
		api.WriteDenial(w, resp)
		return
	}
	api.Write(w, http.StatusOK, resp)
}

// read decodes and checks a request, recording what it asked for.
func (s *Server) read(w http.ResponseWriter, r *http.Request, span trace.Span) (req api.ClearanceRequest, st domain.Station, bad *api.StatusError) {
	invalid := func(status int, code, message string) *api.StatusError {
		return &api.StatusError{Status: status, ErrorResponse: api.ErrorResponse{Code: code, Message: message}}
	}
	if err := api.Read(w, r, &req); err != nil {
		return req, st, invalid(http.StatusBadRequest, api.CodeInvalidRequest, err.Error())
	}
	if !requestID.MatchString(req.RequestID) {
		return req, st, invalid(http.StatusBadRequest, api.CodeInvalidRequest, "request_id must be 8-40 letters or numbers")
	}
	// Derived from the request, so a resend gets the clearance it already has.
	req.ClearanceID = "clr-" + req.RequestID
	span.SetAttributes(telemetry.Ship(req.Ship)...)
	span.SetAttributes(telemetry.Manifest(req.Ship, req.Manifest)...)
	span.SetAttributes(telemetry.ClearanceID.String(req.ClearanceID), telemetry.AttemptNumber.Int(req.Attempt),
		telemetry.Mayday.Bool(req.Mayday), telemetry.StationID.String(req.StationID))
	if err := domain.Validate(req.Ship, req.Manifest); err != nil {
		return req, st, invalid(http.StatusBadRequest, api.CodeInvalidRequest, err.Error())
	}
	st, ok := s.universe.Station(req.StationID)
	if !ok {
		return req, st, invalid(http.StatusNotFound, "unknown_station", req.StationID)
	}
	span.SetAttributes(telemetry.Station(st)...)
	return req, st, nil
}

func fail(w http.ResponseWriter, span trace.Span, e *api.StatusError) {
	span.SetAttributes(telemetry.ErrorType.String(e.Code))
	api.WriteError(w, e.Status, e.Code, e.Message)
}

// stationFailed passes on a station's own error reply, or reports that it did not answer.
func stationFailed(ctx context.Context, w http.ResponseWriter, span trace.Span, st domain.Station, err error) {
	var answered *api.StatusError
	if errors.As(err, &answered) {
		fail(w, span, answered)
		return
	}
	const code = "station_unreachable"
	message := st.Name + " did not answer"
	slog.ErrorContext(ctx, "station did not answer", string(telemetry.StationID), st.ID, "error", err)
	span.SetStatus(codes.Error, "station did not answer")
	span.SetAttributes(telemetry.Docking(domain.DockingFailed, code, message)...)
	span.SetAttributes(telemetry.ErrorType.String(code))
	api.Write(w, http.StatusBadGateway, api.ErrorResponse{Code: code, Message: message, Docking: domain.DockingFailed})
}

// describe records the decision and everything behind it.
func describe(span trace.Span, resp api.ClearanceResponse) {
	span.SetAttributes(telemetry.Decision.String(resp.Decision), telemetry.Replayed.Bool(resp.Replayed))
	span.SetAttributes(telemetry.Checks(resp.Checks)...)
	span.SetAttributes(telemetry.Denial(resp.DenialReasons, resp.Retryable)...)
	if b := resp.Bumped; b != nil {
		span.SetAttributes(telemetry.BumpedClearance.String(b.ClearanceID), telemetry.BumpedShip.String(b.ShipID))
	}
	if b := resp.Bay; b != nil {
		span.SetAttributes(telemetry.Bay(*b)...)
		span.SetAttributes(telemetry.TTL.Float64(resp.TTLSeconds))
		span.SetAttributes(telemetry.Docking(domain.DockingCleared, "", "Cleared to land at bay "+b.ID)...)
	}
	if len(resp.DenialReasons) > 0 {
		span.SetAttributes(telemetry.Docking(domain.DockingDenied, string(resp.DenialReasons[0]), domain.Explain(resp.DenialReasons, resp.Checks))...)
	}
}

func (s *Server) count(ctx context.Context, resp api.ClearanceResponse) {
	labels := []attribute.KeyValue{telemetry.StationID.String(resp.StationID), telemetry.Decision.String(resp.Decision)}
	if len(resp.DenialReasons) > 0 {
		labels = append(labels, telemetry.DenialReason.String(string(resp.DenialReasons[0])))
	}
	s.decisions.Add(ctx, 1, metric.WithAttributes(labels...))
}
