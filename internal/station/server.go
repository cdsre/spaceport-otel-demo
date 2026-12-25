package station

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/domain"
	"spaceport/internal/telemetry"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type Server struct {
	Ledger     *Ledger
	retryAfter time.Duration
}

func NewServer(st domain.Station, retryAfter time.Duration) (*Server, error) {
	s := &Server{retryAfter: retryAfter}
	s.Ledger = NewLedger(st, time.Now, s.recordExpiry)
	m := telemetry.Meter()
	occupied, err := m.Int64ObservableGauge("spaceport.station.bays.occupied", metric.WithUnit("{bay}"),
		metric.WithDescription("Bays reserved or in use"))
	if err != nil {
		return nil, err
	}
	total, err := m.Int64ObservableGauge("spaceport.station.bays.total", metric.WithUnit("{bay}"),
		metric.WithDescription("Bays at the station"))
	if err != nil {
		return nil, err
	}
	id := metric.WithAttributes(attribute.String("spaceport.station.id", st.ID))
	_, err = m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		o.ObserveInt64(occupied, int64(len(st.Bays)-len(s.Ledger.Availability().FreeBays)), id)
		o.ObserveInt64(total, int64(len(st.Bays)), id)
		return nil
	}, occupied, total)
	return s, err
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /reservations", s.reserve)
	mux.HandleFunc("POST /reservations/{id}/landing", s.land)
	mux.HandleFunc("POST /reservations/{id}/departure", s.depart)
	mux.HandleFunc("GET /bays", func(w http.ResponseWriter, _ *http.Request) {
		api.Write(w, http.StatusOK, api.BaysResponse{
			Free: len(s.Ledger.Availability().FreeBays), Total: len(s.Ledger.Station.Bays)})
	})
	return api.Handler(mux)
}

func (s *Server) reserve(w http.ResponseWriter, r *http.Request) {
	span := trace.SpanFromContext(r.Context())
	st := s.Ledger.Station
	span.SetAttributes(telemetry.Station(st)...)
	var req api.ClearanceRequest
	if err := api.Read(w, r, &req); err != nil {
		badRequest(w, span, err)
		return
	}
	span.SetAttributes(telemetry.Ship(req.Ship)...)
	span.SetAttributes(telemetry.Manifest(req.Ship, req.Manifest)...)
	span.SetAttributes(telemetry.ClearanceID.String(req.ClearanceID), telemetry.AttemptNumber.Int(req.Attempt))
	err := domain.Validate(req.Ship, req.Manifest)
	if req.ClearanceID == "" {
		err = errors.Join(err, errors.New("clearance_id is required"))
	}
	if err != nil {
		badRequest(w, span, err)
		return
	}

	d, err := s.Ledger.Reserve(r.Context(), req.ClearanceID, req.Ship, req.Manifest, req.Attempt)
	if err != nil {
		span.SetAttributes(attribute.String("error.type", err.Error()))
		api.WriteError(w, http.StatusConflict, err.Error(), "")
		return
	}
	resp := api.ClearanceResponse{ClearanceID: req.ClearanceID, StationID: st.ID, Decision: api.Denied, Checks: d.Checks}
	if res := d.Reservation; res != nil {
		resp.Decision, resp.Bay = api.Granted, &res.Bay
		resp.TTLSeconds, resp.ExpiresAt = st.ClearanceTTL.Seconds(), &res.ExpiresAt
		span.SetAttributes(telemetry.Bay(res.Bay)...)
		span.SetAttributes(telemetry.TTL.Float64(resp.TTLSeconds))
	} else {
		resp.DenialReasons, resp.Retryable = d.Reasons, d.Retryable
		if d.Retryable {
			resp.RetryAfterSeconds = s.retryAfter.Seconds()
		}
		span.SetAttributes(telemetry.Denial(d.Reasons, d.Retryable)...)
	}
	span.SetAttributes(telemetry.Decision.String(resp.Decision),
		telemetry.BaysFree.Int(len(d.Before.FreeBays)),
		telemetry.PassengersLeft.Int(d.Before.PassengersLeft),
		telemetry.CargoLeft.Float64(d.Before.CargoLeftT))
	span.SetAttributes(telemetry.Checks(d.Checks)...)
	api.Write(w, http.StatusOK, resp)
}

func (s *Server) land(w http.ResponseWriter, r *http.Request) {
	span := trace.SpanFromContext(r.Context())
	var req api.LandingRequest
	if err := api.Read(w, r, &req); err != nil {
		badRequest(w, span, err)
		return
	}
	res, now, err := s.Ledger.Land(r.PathValue("id"), req.ShipID, req.BayID)
	s.describe(span, r.PathValue("id"), res)
	span.SetAttributes(telemetry.BayRequested.String(req.BayID))
	var remaining float64
	if res != nil {
		remaining = res.ExpiresAt.Sub(now).Seconds()
		span.SetAttributes(telemetry.Remaining.Float64(remaining))
	}
	finish(w, span, telemetry.LandingResult, "landed", remaining, err)
}

func (s *Server) depart(w http.ResponseWriter, r *http.Request) {
	span := trace.SpanFromContext(r.Context())
	var req api.DepartureRequest
	if err := api.Read(w, r, &req); err != nil {
		badRequest(w, span, err)
		return
	}
	res, now, err := s.Ledger.Depart(r.PathValue("id"), req.ShipID)
	s.describe(span, r.PathValue("id"), res)
	if res != nil && !res.LandedAt.IsZero() {
		span.SetAttributes(telemetry.DockedDuration.Float64(now.Sub(res.LandedAt).Seconds()))
	}
	finish(w, span, telemetry.DepartureResult, "departed", 0, err)
}

func (s *Server) recordExpiry(r Reservation) {
	ctx, span := telemetry.Tracer().Start(context.Background(), "expire reservation",
		trace.WithNewRoot(), trace.WithLinks(trace.Link{SpanContext: r.Grant}))
	defer span.End()
	s.describe(span, r.ClearanceID, &r)
	span.SetAttributes(telemetry.Remaining.Float64(r.ExpiresAt.Sub(r.FinishedAt).Seconds()))
	slog.InfoContext(ctx, "clearance expired", "spaceport.clearance.id", r.ClearanceID)
}

func (s *Server) describe(span trace.Span, id string, r *Reservation) {
	span.SetAttributes(telemetry.Station(s.Ledger.Station)...)
	span.SetAttributes(telemetry.ClearanceID.String(id))
	if r == nil {
		return
	}
	span.SetAttributes(telemetry.Ship(r.Ship)...)
	span.SetAttributes(telemetry.Manifest(r.Ship, r.Manifest)...)
	span.SetAttributes(telemetry.Bay(r.Bay)...)
	span.SetAttributes(telemetry.AttemptNumber.Int(r.Attempt),
		telemetry.TTL.Float64(s.Ledger.Station.ClearanceTTL.Seconds()))
}

func finish(w http.ResponseWriter, span trace.Span, key attribute.Key, ok string, remaining float64, err error) {
	if err == nil {
		span.SetAttributes(key.String(ok))
		api.Write(w, http.StatusOK, api.StatusResponse{Status: ok, RemainingSeconds: remaining})
		return
	}
	status := http.StatusConflict
	switch {
	case errors.Is(err, ErrUnknown):
		status = http.StatusNotFound
	case errors.Is(err, ErrExpired):
		status = http.StatusGone
	}
	span.SetAttributes(key.String(err.Error()))
	api.WriteError(w, status, err.Error(), "")
}

func badRequest(w http.ResponseWriter, span trace.Span, err error) {
	span.SetAttributes(attribute.String("error.type", "invalid_request"))
	api.WriteError(w, http.StatusBadRequest, "invalid_request", err.Error())
}
