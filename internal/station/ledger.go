// Package station runs one space station: its bays, reservations and API.
package station

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"spaceport/internal/domain"

	"go.opentelemetry.io/otel/trace"
)

type State string

const (
	StateReserved  State = "reserved"
	StateLanded    State = "landed"
	StateExpired   State = "expired"
	StateBumped    State = "bumped"
	StateDeparted  State = "departed"
	StateReclaimed State = "reclaimed"
)

var (
	ErrUnknown   = errors.New("unknown_clearance")
	ErrDuplicate = errors.New("duplicate_clearance")
	ErrWrongShip = errors.New("wrong_ship")
	ErrWrongBay  = errors.New("wrong_bay")
	ErrExpired   = errors.New("clearance_expired")
	ErrBumped    = errors.New("clearance_bumped")
	ErrState     = errors.New("invalid_state")
)

// finishedRetention keeps finished reservations so a late ship hears "expired" rather than "unknown".
const finishedRetention = 10 * time.Minute

type Request struct {
	ClearanceID string
	Ship        domain.Ship
	Manifest    domain.Manifest
	Attempt     int
	Mayday      bool
}

type Reservation struct {
	Request
	Bay        domain.Bay
	State      State
	GrantedAt  time.Time
	ExpiresAt  time.Time
	LandedAt   time.Time
	FinishedAt time.Time
	Grant      trace.SpanContext
	BumpedBy   *Bump // set when a mayday took this bay
}

type Bump struct {
	ClearanceID string
	ShipID      string
	Grant       trace.SpanContext
}

func (r *Reservation) holdsBay() bool { return r.State == StateReserved || r.State == StateLanded }

// Ledger is the single source of truth for a station's bays and capacity.
type Ledger struct {
	Station domain.Station
	maxStay time.Duration
	now     func() time.Time
	// onRelease reports reservations ended by the clock. It is called without the lock held.
	onRelease func(Reservation)

	mu           sync.Mutex
	reservations map[string]*Reservation
}

func NewLedger(st domain.Station, maxStay time.Duration, now func() time.Time, onRelease func(Reservation)) *Ledger {
	if onRelease == nil {
		onRelease = func(Reservation) {}
	}
	return &Ledger{Station: st, maxStay: maxStay, now: now, onRelease: onRelease, reservations: map[string]*Reservation{}}
}

// locked ends overdue reservations, runs fn under the same lock, then reports what it ended.
func (l *Ledger) locked(fn func(now time.Time)) {
	l.mu.Lock()
	now := l.now()
	var released []Reservation
	for id, r := range l.reservations {
		switch {
		case r.State == StateReserved && !now.Before(r.ExpiresAt):
			r.State, r.FinishedAt = StateExpired, now
			released = append(released, *r)
		case r.State == StateLanded && now.Sub(r.LandedAt) >= l.maxStay:
			r.State, r.FinishedAt = StateReclaimed, now
			released = append(released, *r)
		case !r.holdsBay() && now.Sub(r.FinishedAt) > finishedRetention:
			delete(l.reservations, id)
		}
	}
	fn(now)
	l.mu.Unlock()
	for _, r := range released {
		l.onRelease(r)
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

// occupants returns the reservations holding a bay, longest held first.
func (l *Ledger) occupants() []Reservation {
	var out []Reservation
	for _, r := range l.reservations {
		if r.holdsBay() {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b Reservation) int { return a.GrantedAt.Compare(b.GrantedAt) })
	return out
}

func (l *Ledger) Availability() (av domain.Availability) {
	l.locked(func(time.Time) { av = l.availability() })
	return av
}

func (l *Ledger) Occupants() (out []Reservation) {
	l.locked(func(time.Time) { out = l.occupants() })
	return out
}

// Docked returns the reservation if the ship is docked under it.
func (l *Ledger) Docked(clearanceID, shipID string) (*Reservation, error) {
	t, err := l.transition(clearanceID, shipID, func(r *Reservation, _ time.Time) (bool, error) {
		if r.State != StateLanded {
			return false, ErrState
		}
		return false, nil
	})
	return t.Reservation, err
}

type Decision struct {
	domain.Assessment
	Before      domain.Availability // what was left when the request arrived
	Occupants   []Reservation       // who held bays when the request arrived
	Entries     int                 // clearances on record, including finished ones
	At          time.Time
	Reservation *Reservation // nil when denied
	Bumped      *Reservation // the reservation a mayday displaced
	Replayed    bool         // a repeat of a request that was already granted
}

func (l *Ledger) Reserve(ctx context.Context, q Request) (d Decision, err error) {
	l.locked(func(now time.Time) {
		d.At, d.Before, d.Occupants, d.Entries = now, l.availability(), l.occupants(), len(l.reservations)
		if r, ok := l.reservations[q.ClearanceID]; ok {
			if r.State != StateReserved || r.Ship.ID != q.Ship.ID {
				err = ErrDuplicate
				return
			}
			d.Bay, d.Replayed = &r.Bay, true
			cp := *r
			d.Reservation = &cp
			return
		}
		d.Assessment = domain.Assess(q.Ship, q.Manifest, l.Station, d.Before)
		grant := trace.SpanContextFromContext(ctx)
		if d.Bay == nil && q.Mayday {
			l.bump(q, grant, now, &d)
		}
		if d.Bay == nil {
			return
		}
		r := &Reservation{
			Request: q, Bay: *d.Bay, State: StateReserved,
			GrantedAt: now, ExpiresAt: now.Add(l.Station.ClearanceTTL), Grant: grant,
		}
		l.reservations[q.ClearanceID] = r
		cp := *r
		d.Reservation = &cp
	})
	return d, err
}

// bump displaces the most recent reservation whose removal lets the mayday pass every check.
// Landed ships and other maydays are never displaced.
func (l *Ledger) bump(q Request, grant trace.SpanContext, now time.Time, d *Decision) {
	for _, o := range slices.Backward(d.Occupants) {
		victim := l.reservations[o.ClearanceID]
		if victim.State != StateReserved || victim.Mayday {
			continue
		}
		victim.State = StateBumped
		if a := domain.Assess(q.Ship, q.Manifest, l.Station, l.availability()); a.Bay != nil {
			victim.FinishedAt = now
			victim.BumpedBy = &Bump{ClearanceID: q.ClearanceID, ShipID: q.Ship.ID, Grant: grant}
			cp := *victim
			d.Assessment, d.Bumped = a, &cp
			return
		}
		victim.State = StateReserved
	}
}

type Transition struct {
	Reservation *Reservation // set even on error, when one exists
	At          time.Time
	Replayed    bool
}

func (l *Ledger) Land(clearanceID, shipID, bayID string) (Transition, error) {
	return l.transition(clearanceID, shipID, func(r *Reservation, now time.Time) (bool, error) {
		switch {
		case r.State == StateExpired:
			return false, ErrExpired
		case r.State == StateBumped:
			return false, ErrBumped
		case r.State != StateReserved && r.State != StateLanded:
			return false, ErrState
		case r.Bay.ID != bayID:
			return false, ErrWrongBay
		case r.State == StateLanded:
			return true, nil
		}
		r.State, r.LandedAt = StateLanded, now
		return false, nil
	})
}

func (l *Ledger) Depart(clearanceID, shipID string) (Transition, error) {
	return l.transition(clearanceID, shipID, func(r *Reservation, now time.Time) (bool, error) {
		switch r.State {
		case StateDeparted:
			return true, nil
		case StateLanded:
			r.State, r.FinishedAt = StateDeparted, now
			return false, nil
		}
		return false, ErrState
	})
}

func (l *Ledger) transition(id, shipID string, fn func(*Reservation, time.Time) (bool, error)) (t Transition, err error) {
	l.locked(func(now time.Time) {
		t.At = now
		r, ok := l.reservations[id]
		if !ok {
			err = ErrUnknown
			return
		}
		if r.Ship.ID != shipID {
			err = ErrWrongShip
		} else {
			t.Replayed, err = fn(r, now)
		}
		cp := *r
		t.Reservation = &cp
	})
	return t, err
}

// Run ends overdue reservations until ctx ends.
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
