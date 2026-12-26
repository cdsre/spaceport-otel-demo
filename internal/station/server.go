package station

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/control"
	"spaceport/internal/domain"
	"spaceport/internal/logbook"
	"spaceport/internal/telemetry"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type Server struct {
	Ledger     *Ledger
	Timings    domain.Timings
	Conditions func() control.Directives
	Customs    *http.Client
	CustomsURL string
	stale      atomic.Int64 // registry entries that should have been removed
}

func NewServer(st domain.Station, t domain.Timings) (*Server, error) {
	s := &Server{Timings: t, Conditions: func() control.Directives { return control.Directives{} }}
	s.Ledger = NewLedger(st, t.MaxStay, time.Now, s.recordRelease)
	m := telemetry.Meter()
	occupied, err := m.Int64ObservableGauge("spacedemo.station.bays.occupied", metric.WithUnit("{bay}"),
		metric.WithDescription("Bays reserved or in use"))
	if err != nil {
		return nil, err
	}
	total, err := m.Int64ObservableGauge("spacedemo.station.bays.total", metric.WithUnit("{bay}"),
		metric.WithDescription("Bays at the station"))
	if err != nil {
		return nil, err
	}
	id := metric.WithAttributes(telemetry.StationID.String(st.ID))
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
	mux.HandleFunc("POST /reservations/{id}/refuelling", s.refuel)
	mux.HandleFunc("POST /reservations/{id}/customs", s.customs)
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
	span.SetAttributes(telemetry.ClearanceID.String(req.ClearanceID), telemetry.AttemptNumber.Int(req.Attempt),
		telemetry.Mayday.Bool(req.Mayday))
	err := domain.Validate(req.Ship, req.Manifest)
	if req.ClearanceID == "" {
		err = errors.Join(err, errors.New("clearance_id is required"))
	}
	if err != nil {
		badRequest(w, span, err)
		return
	}

	stale := s.lookUp(r.Context(), span)
	d, err := s.Ledger.Reserve(r.Context(), Request{
		ClearanceID: req.ClearanceID, Ship: req.Ship, Manifest: req.Manifest, Attempt: req.Attempt, Mayday: req.Mayday})
	span.SetAttributes(telemetry.RegistryEntries.Int64(int64(d.Entries) + stale))
	if err != nil {
		span.SetAttributes(telemetry.ErrorType.String(err.Error()))
		api.WriteError(w, http.StatusConflict, err.Error(), "")
		return
	}
	resp := api.ClearanceResponse{ClearanceID: req.ClearanceID, StationID: st.ID, Decision: api.Denied, Checks: d.Checks, Replayed: d.Replayed}
	span.SetAttributes(telemetry.Replayed.Bool(d.Replayed))
	occupants := make([]string, len(d.Occupants))
	for i, o := range d.Occupants {
		occupants[i] = o.Ship.ID
	}
	span.SetAttributes(telemetry.Occupants.StringSlice(occupants))
	if len(d.Occupants) > 0 {
		o := d.Occupants[0]
		span.SetAttributes(telemetry.LongestStayShip.String(o.Ship.ID), telemetry.LongestStay.Float64(d.At.Sub(o.GrantedAt).Seconds()))
	}
	if b := d.Bumped; b != nil {
		resp.Bumped = &api.Bumped{ClearanceID: b.ClearanceID, ShipID: b.Ship.ID}
		span.SetAttributes(telemetry.BumpedClearance.String(b.ClearanceID), telemetry.BumpedShip.String(b.Ship.ID))
		span.AddLink(trace.Link{SpanContext: b.Grant})
		logbook.Warn("traffic", "mayday from %s, reservation for %s withdrawn", req.Ship.Name, b.Ship.Name)
	}
	if res := d.Reservation; res != nil {
		resp.Decision, resp.Bay = api.Granted, &res.Bay
		resp.TTLSeconds, resp.ExpiresAt = st.ClearanceTTL.Seconds(), &res.ExpiresAt
		span.SetAttributes(telemetry.Bay(res.Bay)...)
		span.SetAttributes(telemetry.TTL.Float64(resp.TTLSeconds))
		span.SetAttributes(telemetry.Docking(domain.DockingCleared, "", "Cleared to land at bay "+res.Bay.ID)...)
		logbook.Info("bays", "bay %s reserved for %s", res.Bay.ID, req.Ship.Name)
	} else {
		logbook.Info("bays", "no bay for %s: %v", req.Ship.Name, d.Reasons)
		resp.DenialReasons, resp.Retryable = d.Reasons, d.Retryable
		if d.Retryable {
			resp.RetryAfterSeconds = s.Timings.Approach.Min.Seconds()
		}
		span.SetAttributes(telemetry.Denial(d.Reasons, d.Retryable)...)
		span.SetAttributes(telemetry.Docking(domain.DockingDenied, string(d.Reasons[0]), domain.Explain(d.Reasons, d.Checks))...)
	}
	span.SetAttributes(telemetry.Decision.String(resp.Decision),
		telemetry.BaysFree.Int(len(d.Before.FreeBays)),
		telemetry.PassengersLeft.Int(d.Before.PassengersLeft),
		telemetry.CargoLeft.Float64(d.Before.CargoLeftT))
	span.SetAttributes(telemetry.Checks(d.Checks)...)
	if resp.Decision == api.Denied {
		api.WriteDenial(w, resp)
		return
	}
	api.Write(w, http.StatusOK, resp)
}

// lookUp searches the clearance registry and returns how many stale entries it passed.
func (s *Server) lookUp(ctx context.Context, span trace.Span) int64 {
	// The limit stays within the authority's timeout.
	const perRequest, perEntry, limit = 40, 500 * time.Microsecond, 1500 * time.Millisecond
	started := time.Now()
	var stale int64
	if s.Conditions().RegistryLeak {
		stale = s.stale.Add(perRequest)
		wait(ctx, min(time.Duration(stale)*perEntry, limit))
	} else {
		s.stale.Store(0)
	}
	span.SetAttributes(telemetry.RegistryLookup.Float64(time.Since(started).Seconds()))
	return stale
}

func (s *Server) land(w http.ResponseWriter, r *http.Request) {
	span := trace.SpanFromContext(r.Context())
	var req api.LandingRequest
	if err := api.Read(w, r, &req); err != nil {
		badRequest(w, span, err)
		return
	}
	t, err := s.Ledger.Land(r.PathValue("id"), req.ShipID, req.BayID)
	res := t.Reservation
	s.describe(span, r.PathValue("id"), res)
	span.SetAttributes(telemetry.BayRequested.String(req.BayID), telemetry.Replayed.Bool(t.Replayed))
	var remaining float64
	if res != nil {
		remaining = res.ExpiresAt.Sub(t.At).Seconds()
		span.SetAttributes(telemetry.Remaining.Float64(remaining))
		if b := res.BumpedBy; b != nil {
			span.SetAttributes(telemetry.BumpedByShip.String(b.ShipID))
			span.AddLink(trace.Link{SpanContext: b.Grant})
		}
	}
	if err != nil {
		msg := refusal(err, res, req.BayID, remaining)
		span.SetAttributes(telemetry.LandingResult.String(err.Error()))
		span.SetAttributes(telemetry.Docking(refusedStatus(err), err.Error(), msg)...)
		logbook.Warn("bays", "landing refused at bay %s: %v", req.BayID, err)
		body := api.ErrorResponse{Code: err.Error(), Message: msg, Docking: refusedStatus(err)}
		if res != nil {
			body.RemainingSeconds = &remaining
		}
		api.Write(w, statusFor(err), body)
		return
	}
	if !t.Replayed {
		clamp := s.clamp(res, req.TouchdownMassT)
		span.SetAttributes(telemetry.ClampDuration.Float64(clamp.Seconds()),
			telemetry.MeasuredMass.Float64(req.TouchdownMassT),
			telemetry.MassDiscrepancy.Float64(req.TouchdownMassT-domain.GrossMassT(res.Ship, res.Manifest)))
		logbook.Info("bays", "touchdown at bay %s, %.1f t on the scales", res.Bay.ID, req.TouchdownMassT)
		wait(r.Context(), clamp)
		logbook.Info("bays", "bay %s clamps closed", res.Bay.ID)
	}
	span.SetAttributes(telemetry.Docking(domain.DockingLanded, "", fmt.Sprintf("Landed at bay %s with %.1f s to spare", res.Bay.ID, remaining))...)
	finish(w, span, telemetry.LandingResult, "landed", remaining, nil)
}

func refusedStatus(err error) string {
	switch {
	case errors.Is(err, ErrExpired):
		return domain.DockingExpired
	case errors.Is(err, ErrBumped):
		return domain.DockingBumped
	}
	return domain.DockingRefused
}

// refusal says in one sentence why a ship may not land.
func refusal(err error, r *Reservation, bay string, remaining float64) string {
	switch {
	case errors.Is(err, ErrExpired):
		return fmt.Sprintf("Arrived %.1f s after the clearance for bay %s expired", -remaining, r.Bay.ID)
	case errors.Is(err, ErrBumped):
		return fmt.Sprintf("Bay %s was given to %s, which declared a mayday", r.Bay.ID, r.BumpedBy.ShipID)
	case errors.Is(err, ErrWrongBay):
		return fmt.Sprintf("Tried to land at bay %s but was assigned bay %s", bay, r.Bay.ID)
	case errors.Is(err, ErrWrongShip):
		return "This clearance belongs to another ship"
	case errors.Is(err, ErrUnknown):
		return "The station has no record of this clearance"
	}
	return "This clearance has already been used"
}

// clamp is how long the bay takes to secure the ship.
func (s *Server) clamp(r *Reservation, massT float64) time.Duration {
	if d := s.Conditions(); d.SlowBay == r.Bay.ID && massT > d.SlowAboveT {
		return s.Timings.SlowClamping.Pick()
	}
	return s.Timings.Clamping.Pick()
}

func (s *Server) depart(w http.ResponseWriter, r *http.Request) {
	span := trace.SpanFromContext(r.Context())
	var req api.DepartureRequest
	if err := api.Read(w, r, &req); err != nil {
		badRequest(w, span, err)
		return
	}
	t, err := s.Ledger.Depart(r.PathValue("id"), req.ShipID)
	res := t.Reservation
	s.describe(span, r.PathValue("id"), res)
	span.SetAttributes(telemetry.Replayed.Bool(t.Replayed))
	if res != nil && !res.LandedAt.IsZero() {
		span.SetAttributes(telemetry.DockedDuration.Float64(t.At.Sub(res.LandedAt).Seconds()))
	}
	if err == nil && !t.Replayed {
		logbook.Info("bays", "bay %s released", res.Bay.ID)
	}
	finish(w, span, telemetry.DepartureResult, "departed", 0, err)
}

// docked reads a service request from a ship and checks it is in a bay here.
func (s *Server) docked(w http.ResponseWriter, r *http.Request) (*Reservation, bool) {
	span := trace.SpanFromContext(r.Context())
	var req api.DepartureRequest
	if err := api.Read(w, r, &req); err != nil {
		badRequest(w, span, err)
		return nil, false
	}
	res, err := s.Ledger.Docked(r.PathValue("id"), req.ShipID)
	s.describe(span, r.PathValue("id"), res)
	if err != nil {
		span.SetAttributes(telemetry.ErrorType.String(err.Error()))
		api.WriteError(w, statusFor(err), err.Error(), "")
		return nil, false
	}
	return res, true
}

func (s *Server) refuel(w http.ResponseWriter, r *http.Request) {
	res, ok := s.docked(w, r)
	if !ok {
		return
	}
	span := trace.SpanFromContext(r.Context())
	d := s.Timings.Refuelling.Pick()
	fault := s.Conditions().PumpFault && res.Manifest.HazardClass >= 1
	if fault {
		d /= 10
	}
	span.SetAttributes(telemetry.RefuelTime.Float64(d.Seconds()))
	logbook.Info("fuel", "pumping at bay %s", res.Bay.ID)
	wait(r.Context(), d)
	if r.Context().Err() != nil {
		span.SetAttributes(telemetry.ErrorType.String("cancelled"))
		return
	}
	if fault {
		logbook.Warn("fuel", "pump stopped at bay %s", res.Bay.ID)
		span.SetAttributes(telemetry.RefuelResult.String("pump_stopped"), telemetry.ErrorType.String("pump_stopped"))
		api.WriteError(w, http.StatusInternalServerError, "pump_stopped", "The fuel pump stopped before the tanks were full")
		return
	}
	span.SetAttributes(telemetry.RefuelResult.String("refuelled"))
	logbook.Info("fuel", "tanks full at bay %s", res.Bay.ID)
	api.Write(w, http.StatusOK, api.ServiceResponse{Result: "refuelled"})
}

func (s *Server) customs(w http.ResponseWriter, r *http.Request) {
	res, ok := s.docked(w, r)
	if !ok {
		return
	}
	span := trace.SpanFromContext(r.Context())
	var out api.ServiceResponse
	err := api.Post(r.Context(), s.Customs, s.CustomsURL, "/inspections", "/inspections", api.InspectionRequest{
		ClearanceID: res.ClearanceID, StationID: s.Ledger.Station.ID, Ship: res.Ship, Manifest: res.Manifest}, &out)
	if err != nil {
		span.SetAttributes(telemetry.ErrorType.String("customs_unreachable"))
		slog.ErrorContext(r.Context(), "customs did not answer", "error", err)
		api.WriteError(w, http.StatusBadGateway, "customs_unreachable", "Customs did not answer")
		return
	}
	span.SetAttributes(telemetry.CustomsResult.String(out.Result), telemetry.CustomsQueueTime.Float64(out.QueuedSeconds),
		telemetry.InspectionTime.Float64(out.InspectionSeconds), telemetry.InspectorID.String(out.Inspector))
	api.Write(w, http.StatusOK, out)
}

func (s *Server) recordRelease(r Reservation) {
	name, msg := "expire reservation", "clearance expired"
	if r.State == StateReclaimed {
		name, msg = "reclaim bay", "bay reclaimed from a silent ship"
	}
	ctx, span := telemetry.Tracer().Start(context.Background(), name,
		trace.WithNewRoot(), trace.WithLinks(trace.Link{SpanContext: r.Grant}))
	defer span.End()
	s.describe(span, r.ClearanceID, &r)
	span.SetAttributes(telemetry.Remaining.Float64(r.ExpiresAt.Sub(r.FinishedAt).Seconds()))
	if r.State == StateExpired {
		span.SetAttributes(telemetry.Docking(domain.DockingExpired, ErrExpired.Error(),
			fmt.Sprintf("%s did not land at bay %s within %.0f s", r.Ship.Name, r.Bay.ID, s.Ledger.Station.ClearanceTTL.Seconds()))...)
	}
	slog.InfoContext(ctx, msg, "spacedemo.clearance.id", r.ClearanceID)
	logbook.Warn("bays", "%s, bay %s released", msg, r.Bay.ID)
}

// Status describes the station for the map.
func (s *Server) Status() control.Status {
	st := s.Ledger.Station
	out := control.Status{ID: st.ID, Role: "station", Name: st.Name, Alliance: st.Alliance}
	held := map[string]Reservation{}
	for _, r := range s.Ledger.Occupants() {
		held[r.Bay.ID] = r
	}
	for _, b := range st.Bays {
		bay := control.BayStatus{ID: b.ID, State: "free"}
		if r, ok := held[b.ID]; ok {
			bay.State, bay.Ship = string(r.State), r.Ship.Name
		}
		out.Bays = append(out.Bays, bay)
	}
	return out
}

func wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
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
	span.SetAttributes(telemetry.AttemptNumber.Int(r.Attempt), telemetry.Mayday.Bool(r.Mayday),
		telemetry.TTL.Float64(s.Ledger.Station.ClearanceTTL.Seconds()))
}

func finish(w http.ResponseWriter, span trace.Span, key attribute.Key, ok string, remaining float64, err error) {
	if err == nil {
		span.SetAttributes(key.String(ok))
		api.Write(w, http.StatusOK, api.StatusResponse{Status: ok, RemainingSeconds: remaining})
		return
	}
	span.SetAttributes(key.String(err.Error()))
	api.WriteError(w, statusFor(err), err.Error(), "")
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, ErrUnknown):
		return http.StatusNotFound
	case errors.Is(err, ErrExpired), errors.Is(err, ErrBumped):
		return http.StatusGone
	}
	return http.StatusConflict
}

func badRequest(w http.ResponseWriter, span trace.Span, err error) {
	span.SetAttributes(telemetry.ErrorType.String(api.CodeInvalidRequest))
	api.WriteError(w, http.StatusBadRequest, api.CodeInvalidRequest, err.Error())
}
