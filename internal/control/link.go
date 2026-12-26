package control

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// Link reports status to traffic control and holds the latest directives.
// A nil Link is valid and does nothing.
type Link struct {
	url    string
	client *http.Client
	status func() Status // extra fields computed at send time
	kick   chan struct{}

	mu         sync.Mutex
	current    Status
	flight     *Flight
	directives Directives
}

func NewLink(url string, s Status, refresh func() Status) *Link {
	// A plain client: check-ins are not traced.
	return &Link{url: url, client: &http.Client{Timeout: 2 * time.Second}, current: s, status: refresh, kick: make(chan struct{}, 1)}
}

func (l *Link) Directives() Directives {
	if l == nil {
		return Directives{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.directives
}

// Update changes the reported status and sends it soon.
func (l *Link) Update(fn func(*Status)) {
	if l == nil {
		return
	}
	l.mu.Lock()
	fn(&l.current)
	l.mu.Unlock()
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

func (l *Link) SetFlight(f Flight) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.flight = &f
	l.mu.Unlock()
	l.Update(func(*Status) {})
}

// Run checks in until ctx ends. When traffic control is silent, conditions return to normal.
func (l *Link) Run(ctx context.Context) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	failures := 0
	for {
		d, err := l.checkIn(ctx)
		if err == nil {
			failures = 0
		} else if failures++; failures > 5 {
			d = Directives{}
		}
		if err == nil || failures > 5 {
			l.mu.Lock()
			l.directives = d
			l.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-l.kick:
		}
	}
}

// Send checks in once and ignores the directives, for one-shot ships.
func (l *Link) Send(ctx context.Context) {
	for {
		_, _ = l.checkIn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-l.kick:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (l *Link) checkIn(ctx context.Context) (d Directives, err error) {
	l.mu.Lock()
	in := CheckIn{Status: l.current, Flight: l.flight}
	l.mu.Unlock()
	if l.status != nil {
		in.Status = l.status()
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return d, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url+"/checkin", bytes.NewReader(raw))
	if err != nil {
		return d, err
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return d, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return d, fmt.Errorf("check in: %s", resp.Status)
	}
	return d, json.NewDecoder(resp.Body).Decode(&d)
}
