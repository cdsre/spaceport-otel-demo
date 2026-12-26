// Package api holds the JSON messages exchanged between ships, the authority and stations.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"spaceport/internal/domain"
	"spaceport/internal/telemetry"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	Granted = "granted"
	Denied  = "denied"
)

// CodeInvalidRequest is the error code for a request that cannot be read or fails validation.
const CodeInvalidRequest = "invalid_request"

type ClearanceRequest struct {
	RequestID   string          `json:"request_id"`             // the same for every resend of one request
	ClearanceID string          `json:"clearance_id,omitempty"` // set by the authority
	Mayday      bool            `json:"mayday,omitempty"`
	StationID   string          `json:"station_id"`
	Attempt     int             `json:"attempt"`
	Ship        domain.Ship     `json:"ship"`
	Manifest    domain.Manifest `json:"manifest"`
}

// ClearanceResponse is sent with 200 when granted. A denial is a 403 or 409 and also fills in the error fields.
type ClearanceResponse struct {
	ErrorResponse
	ClearanceID       string          `json:"clearance_id"`
	StationID         string          `json:"station_id"`
	StationURL        string          `json:"station_url,omitempty"`
	Decision          string          `json:"decision"`
	DenialReasons     []domain.Reason `json:"denial_reasons,omitempty"`
	Retryable         bool            `json:"retryable,omitempty"`
	RetryAfterSeconds float64         `json:"retry_after_s,omitempty"`
	Bay               *domain.Bay     `json:"bay,omitempty"`
	TTLSeconds        float64         `json:"ttl_s,omitempty"`
	ExpiresAt         *time.Time      `json:"expires_at,omitempty"`
	Checks            []domain.Check  `json:"checks,omitempty"`
	Bumped            *Bumped         `json:"bumped,omitempty"`
	Replayed          bool            `json:"replayed,omitempty"`
}

// Bumped is the reservation a mayday displaced.
type Bumped struct {
	ClearanceID string `json:"clearance_id"`
	ShipID      string `json:"ship_id"`
}

type LandingRequest struct {
	ShipID string `json:"ship_id"`
	BayID  string `json:"bay_id"`
	// TouchdownMassT is the real mass pressing on the bay, which the station weighs.
	TouchdownMassT float64 `json:"touchdown_mass_t"`
}

type DepartureRequest struct {
	ShipID string `json:"ship_id"`
}

type StatusResponse struct {
	Status           string  `json:"status"`
	RemainingSeconds float64 `json:"remaining_s,omitempty"`
}

type InspectionRequest struct {
	ClearanceID string          `json:"clearance_id"`
	StationID   string          `json:"station_id"`
	Ship        domain.Ship     `json:"ship"`
	Manifest    domain.Manifest `json:"manifest"`
}

type ServiceResponse struct {
	Result            string  `json:"result"`
	QueuedSeconds     float64 `json:"queued_s,omitempty"`
	InspectionSeconds float64 `json:"inspection_s,omitempty"`
	Inspector         string  `json:"inspector,omitempty"`
}

type BaysResponse struct {
	Free  int `json:"free"`
	Total int `json:"total"`
}

type ErrorResponse struct {
	Code    string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
	Docking string `json:"docking_status,omitempty"` // what this means for the ship
	// RemainingSeconds is set when a landing is refused, and is negative for a late ship.
	RemainingSeconds *float64 `json:"remaining_s,omitempty"`
}

// StatusError is a non-2xx reply.
type StatusError struct {
	Status int
	ErrorResponse
}

func (e *StatusError) Error() string { return fmt.Sprintf("%d %s %s", e.Status, e.Code, e.Message) }

func Write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func WriteError(w http.ResponseWriter, status int, code, message string) {
	Write(w, status, ErrorResponse{Code: code, Message: message})
}

func Read(w http.ResponseWriter, r *http.Request, into any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(into)
}

type templateKey struct{}
type resendKey struct{}

// NewClient returns a traced client whose spans are named by URL template. The timeout covers one send.
// base carries the requests, so faults in it are visible on each client span.
func NewClient(timeout time.Duration, base http.RoundTripper) *http.Client {
	if base == nil {
		base = http.DefaultTransport
	}
	annotate := roundTripper(func(r *http.Request) (*http.Response, error) {
		span := trace.SpanFromContext(r.Context())
		if t, ok := r.Context().Value(templateKey{}).(string); ok {
			span.SetAttributes(attribute.String("url.template", t))
		}
		if n, ok := r.Context().Value(resendKey{}).(int); ok && n > 0 {
			span.SetAttributes(attribute.Int("http.request.resend_count", n))
		}
		resp, err := base.RoundTrip(r)
		if err == nil && resp.StatusCode >= 400 {
			explain(span, resp)
		}
		return resp, err
	})
	return &http.Client{Timeout: timeout, Transport: otelhttp.NewTransport(annotate,
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			t, _ := r.Context().Value(templateKey{}).(string)
			return r.Method + " " + t
		}))}
}

// explain copies the reason in an error reply onto the client span that received it.
func explain(span trace.Span, resp *http.Response) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	body := &explainedBody{Reader: bytes.NewReader(raw)}
	resp.Body = body
	var e ErrorResponse
	if err != nil || json.Unmarshal(raw, &e) != nil || e.Message == "" {
		return
	}
	if e.Docking != "" {
		span.SetAttributes(telemetry.Docking(e.Docking, e.Code, e.Message)...)
	}
	body.onRead = func() { span.SetStatus(codes.Error, e.Message) }
}

// explainedBody sets the span's status when first read, because otelhttp clears the message
// just before it hands the response over.
type explainedBody struct {
	io.Reader
	onRead func()
}

func (b *explainedBody) Read(p []byte) (int, error) {
	if b.onRead != nil {
		b.onRead()
		b.onRead = nil
	}
	return b.Reader.Read(p)
}

func (b *explainedBody) Close() error { return nil }

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const (
	maxSends    = 4
	resendPause = 200 * time.Millisecond
)

// PostRetry resends when no reply arrives, so the receiver must recognise repeats.
// It returns how many resends were needed.
func PostRetry(ctx context.Context, c *http.Client, base, template, path string, body, into any) (resends int, err error) {
	for {
		err = Post(context.WithValue(ctx, resendKey{}, resends), c, base, template, path, body, into)
		var se *StatusError
		if err == nil || errors.As(err, &se) || resends == maxSends-1 || ctx.Err() != nil {
			return resends, err
		}
		select {
		case <-ctx.Done():
			return resends, err
		case <-time.After(resendPause):
			resends++
		}
	}
}

// WriteDenial replies 403 for an alliance mismatch and 409 when the station cannot take the ship.
func WriteDenial(w http.ResponseWriter, resp ClearanceResponse) {
	resp.Docking, resp.Message = domain.DockingDenied, domain.Explain(resp.DenialReasons, resp.Checks)
	status := http.StatusConflict
	if len(resp.DenialReasons) > 0 {
		resp.Code = string(resp.DenialReasons[0])
		if resp.DenialReasons[0] == domain.ReasonAlliance {
			status = http.StatusForbidden
		}
	}
	Write(w, status, resp)
}

// WasDenied reports whether err is a denial, in which case resp holds the details.
func WasDenied(err error, resp ClearanceResponse) bool {
	var se *StatusError
	return errors.As(err, &se) && resp.Decision == Denied
}

// Post sends JSON to base+path. template is the low-cardinality form of path.
// An error reply is returned as a StatusError and also decoded into the result.
func Post(ctx context.Context, c *http.Client, base, template, path string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, templateKey{}, template)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		se := &StatusError{Status: resp.StatusCode}
		_ = json.Unmarshal(data, &se.ErrorResponse)
		_ = json.Unmarshal(data, into)
		return se
	}
	return json.Unmarshal(data, into)
}

// Handler adds /healthz and server tracing to a mux.
func Handler(mux *http.ServeMux) http.Handler {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return otelhttp.NewHandler(otelhttp.RouteMiddleware(mux), "http.server", otelhttp.WithRouteTracking(),
		otelhttp.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/healthz" }))
}
