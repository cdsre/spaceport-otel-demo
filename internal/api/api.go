// Package api holds the JSON messages exchanged between ships, the authority and stations.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"spaceport/internal/domain"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	Granted = "granted"
	Denied  = "denied"
)

type ClearanceRequest struct {
	ClearanceID string          `json:"clearance_id,omitempty"` // set by the authority
	StationID   string          `json:"station_id"`
	Attempt     int             `json:"attempt"`
	Ship        domain.Ship     `json:"ship"`
	Manifest    domain.Manifest `json:"manifest"`
}

type ClearanceResponse struct {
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
}

type LandingRequest struct {
	ShipID string `json:"ship_id"`
	BayID  string `json:"bay_id"`
}

type DepartureRequest struct {
	ShipID string `json:"ship_id"`
}

type StatusResponse struct {
	Status           string  `json:"status"`
	RemainingSeconds float64 `json:"remaining_s,omitempty"`
}

type BaysResponse struct {
	Free  int `json:"free"`
	Total int `json:"total"`
}

type ErrorResponse struct {
	Code    string `json:"error"`
	Message string `json:"message,omitempty"`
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

// NewClient returns a traced client whose spans are named by URL template.
func NewClient(timeout time.Duration) *http.Client {
	annotate := roundTripper(func(r *http.Request) (*http.Response, error) {
		if t, ok := r.Context().Value(templateKey{}).(string); ok {
			trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("url.template", t))
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	return &http.Client{Timeout: timeout, Transport: otelhttp.NewTransport(annotate,
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			t, _ := r.Context().Value(templateKey{}).(string)
			return r.Method + " " + t
		}))}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Post sends JSON to base+path. template is the low-cardinality form of path.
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
