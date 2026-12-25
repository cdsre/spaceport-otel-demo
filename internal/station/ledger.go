// Package station runs one space station: its bays, reservations and API.
package station

import (
	"context"
	"errors"
	"sync"
	"time"

	"spaceport/internal/domain"

	"go.opentelemetry.io/otel/trace"
)

type State string

const (
	StateReserved State = "reserved"
	StateLanded   State = "landed"
	StateExpired  State = "expired"
	StateDeparted State = "departed"
)

var (
	ErrUnknown   = errors.New("unknown_clearance")
	ErrDuplicate = errors.New("duplicate_clearance")
	ErrWrongShip = errors.New("wrong_ship")
	ErrWrongBay  = errors.New("wrong_bay")
	ErrExpired   = errors.New("clearance_expired")
	ErrState     = errors.New("invalid_state")
)

// finishedRetention keeps finished reservations so a late ship hears "expired" rather than "unknown".
const finishedRetention = 10 * time.Minute

type Reservation struct {
	ClearanceID string
	Ship        domain.Ship
	Manifest    domain.Manifest
	Attempt     int
	Bay         domain.Bay
	State       State
	GrantedAt   time.Time
	ExpiresAt   time.Time
	LandedAt    time.Time
	FinishedAt  time.Time
	Grant       trace.SpanContext
}

func (r *Reservation) holdsBay() bool { return r.State == StateReserved || r.State == StateLanded }

// Ledger is the single source of truth for a station's bays and capacity.
type Ledger struct {
	Station domain.Station
	now     func() time.Time
	// onExpire is called without the lock held.
	onExpire func(Reservation)

	mu           sync.Mutex
	reservations map[string]*Reservation
}

func NewLedger(st domain.Station, now func() time.Time, onExpire func(Reservation)) *Ledger {
	if onExpire == nil {
		onExpire = func(Reservation) {}
	}
	return &Ledger{Station: st, now: now, onExpire: onExpire, reservations: map[string]*Reservation{}}
}

// locked expires overdue reservations, runs fn under the same lock, then reports the expiries.
func (l *Ledger) locked(fn func(now time.Time)) {
	l.mu.Lock()
	now := l.now()
	var expired []Reservation
	for id, r := range l.reservations {
		switch {
		case r.State == StateReserved && !now.Before(r.ExpiresAt):
			r.State, r.FinishedAt = StateExpired, now
			expired = append(expired, *r)
		case !r.holdsBay() && now.Sub(r.FinishedAt) > finishedRetention:
			delete(l.reservations, id)
		}
	}
	fn(now)
	l.mu.Unlock()
	for _, r := range expired {
		l.onExpire(r)
	}
}

func (l *Ledger) availability() domain.Availability {
	av := domain.Availability{PassengersLeft: l.Station.PassengerCapacity, CargoLeftT: l.Station.CargoCapacityT}
	taken := map[string]bool{}
	for _, r := range l.reservations {
		if r.holdsBay() {
			taken[r.Bay.ID] = true
			av.PassengersLeft -= r.Manifest.Passengers
			av.CargoLeftT -= r.Manifest.CargoMassT
		}
	}
	for _, b := range l.Station.Bays {
		if !taken[b.ID] {
			av.FreeBays = append(av.FreeBays, b)
		}
	}
	return av
}

func (l *Ledger) Availability() (av domain.Availability) {
	l.locked(func(time.Time) { av = l.availability() })
	return av
}

type Decision struct {
	domain.Assessment
	Before      domain.Availability // what was left when the decision was made
	Reservation *Reservation        // nil when denied
}

func (l *Ledger) Reserve(ctx context.Context, clearanceID string, s domain.Ship, m domain.Manifest, attempt int) (d Decision, err error) {
	l.locked(func(now time.Time) {
		if _, ok := l.reservations[clearanceID]; ok {
			err = ErrDuplicate
			return
		}
		d.Before = l.availability()
		d.Assessment = domain.Assess(s, m, l.Station, d.Before)
		if d.Bay == nil {
			return
		}
		r := &Reservation{
			ClearanceID: clearanceID, Ship: s, Manifest: m, Attempt: attempt, Bay: *d.Bay,
			State: StateReserved, GrantedAt: now, ExpiresAt: now.Add(l.Station.ClearanceTTL),
			Grant: trace.SpanContextFromContext(ctx),
		}
		l.reservations[clearanceID] = r
		cp := *r
		d.Reservation = &cp
	})
	return d, err
}

// Land returns the reservation even on error, when one exists, so callers can record it.
func (l *Ledger) Land(clearanceID, shipID, bayID string) (*Reservation, time.Time, error) {
	return l.transition(clearanceID, shipID, func(r *Reservation, now time.Time) error {
		switch {
		case r.State == StateExpired:
			return ErrExpired
		case r.State != StateReserved:
			return ErrState
		case r.Bay.ID != bayID:
			return ErrWrongBay
		}
		r.State, r.LandedAt = StateLanded, now
		return nil
	})
}

func (l *Ledger) Depart(clearanceID, shipID string) (*Reservation, time.Time, error) {
	return l.transition(clearanceID, shipID, func(r *Reservation, now time.Time) error {
		if r.State != StateLanded {
			return ErrState
		}
		r.State, r.FinishedAt = StateDeparted, now
		return nil
	})
}

func (l *Ledger) transition(id, shipID string, fn func(*Reservation, time.Time) error) (out *Reservation, at time.Time, err error) {
	l.locked(func(now time.Time) {
		at = now
		r, ok := l.reservations[id]
		if !ok {
			err = ErrUnknown
			return
		}
		if r.Ship.ID != shipID {
			err = ErrWrongShip
		} else {
			err = fn(r, now)
		}
		cp := *r
		out = &cp
	})
	return out, at, err
}

// Run expires overdue reservations until ctx ends.
func (l *Ledger) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.locked(func(time.Time) {})
		}
	}
}
