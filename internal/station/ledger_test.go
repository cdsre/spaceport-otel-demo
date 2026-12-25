package station

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"spaceport/internal/domain"
)

type clock struct{ ns atomic.Int64 }

func (c *clock) now() time.Time          { return time.Unix(0, c.ns.Load()) }
func (c *clock) advance(d time.Duration) { c.ns.Add(int64(d)) }

func testStation() domain.Station {
	return domain.Station{ID: "pin", Name: "Pin", Kind: "station", Alliance: domain.Neutral, ClearanceTTL: 10 * time.Second,
		PassengerCapacity: 10, CargoCapacityT: 100,
		Bays: []domain.Bay{{ID: "P1", MaxLengthM: 50, MaxMassT: 500, Collars: []string{"ring"}, HazmatRating: 1}}}
}

func testShip(id string) domain.Ship {
	return domain.Ship{ID: id, Alliance: domain.Neutral, LengthM: 40, DryMassT: 90, Collar: "ring", NavFirmware: "1"}
}

var cargo = domain.Manifest{VoyageID: "v", CargoMassT: 60, Passengers: 8}

func reserve(t *testing.T, l *Ledger, id string) Decision {
	t.Helper()
	d, err := l.Reserve(context.Background(), Request{ClearanceID: id, Ship: testShip("s"), Manifest: cargo, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLastBayHasOneWinner(t *testing.T) {
	c := &clock{}
	l := NewLedger(testStation(), time.Hour*24, c.now, nil)
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			d, err := l.Reserve(context.Background(), Request{ClearanceID: fmt.Sprint(i), Ship: testShip("s"), Manifest: domain.Manifest{VoyageID: "v"}, Attempt: 1})
			if err == nil && d.Reservation != nil {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d ships won one bay", won.Load())
	}
}

func TestLandingDeadline(t *testing.T) {
	for _, tc := range []struct {
		after time.Duration
		want  error
	}{{10*time.Second - 1, nil}, {10 * time.Second, ErrExpired}, {time.Minute, ErrExpired}} {
		c := &clock{}
		expired := 0
		l := NewLedger(testStation(), time.Hour*24, c.now, func(Reservation) { expired++ })
		reserve(t, l, "a")
		c.advance(tc.after)
		if _, err := l.Land("a", "s", "P1"); !errors.Is(err, tc.want) {
			t.Errorf("after %v: %v", tc.after, err)
		}
		l.Availability()
		if want := map[bool]int{true: 1}[tc.want != nil]; expired != want {
			t.Errorf("after %v: %d expiries reported", tc.after, expired)
		}
	}
}

func TestExpiryAndDepartureRestoreCapacity(t *testing.T) {
	for _, how := range []string{"expiry", "departure"} {
		t.Run(how, func(t *testing.T) {
			c := &clock{}
			l := NewLedger(testStation(), time.Hour*24, c.now, nil)
			reserve(t, l, "a")
			if d := reserve(t, l, "b"); d.Reservation != nil || !d.Retryable {
				t.Fatalf("second ship should be told to retry: %+v", d)
			}
			if how == "expiry" {
				c.advance(10 * time.Second)
			} else {
				if _, err := l.Land("a", "s", "P1"); err != nil {
					t.Fatal(err)
				}
				c.advance(time.Hour)
				if len(l.Availability().FreeBays) != 0 {
					t.Fatal("a landed ship keeps its bay past the clearance deadline")
				}
				if _, err := l.Depart("a", "s"); err != nil {
					t.Fatal(err)
				}
			}
			if av := l.Availability(); len(av.FreeBays) != 1 || av.PassengersLeft != 10 || av.CargoLeftT != 100 {
				t.Fatalf("capacity not restored: %+v", av)
			}
		})
	}
}

func TestInvalidTransitions(t *testing.T) {
	c := &clock{}
	l := NewLedger(testStation(), time.Hour*24, c.now, nil)
	reserve(t, l, "a")
	check := func(what string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("%s: got %v want %v", what, err, want)
		}
	}
	_, err := l.Land("nope", "s", "P1")
	check("unknown", err, ErrUnknown)
	_, err = l.Land("a", "other", "P1")
	check("wrong ship", err, ErrWrongShip)
	_, err = l.Land("a", "s", "P9")
	check("wrong bay", err, ErrWrongBay)
	_, err = l.Depart("a", "s")
	check("depart before landing", err, ErrState)
	_, err = l.Reserve(context.Background(), Request{ClearanceID: "a", Ship: testShip("other"), Manifest: cargo, Attempt: 1})
	check("another ship reusing a clearance", err, ErrDuplicate)
	_, err = l.Land("a", "s", "P1")
	check("correct bay after a wrong one", err, nil)
	_, err = l.Reserve(context.Background(), Request{ClearanceID: "a", Ship: testShip("s"), Manifest: cargo, Attempt: 1})
	check("reserving after landing", err, ErrDuplicate)
}

func TestFinishedReservationsArePurged(t *testing.T) {
	c := &clock{}
	l := NewLedger(testStation(), time.Hour*24, c.now, nil)
	reserve(t, l, "a")
	c.advance(10 * time.Second)
	l.Availability()
	c.advance(finishedRetention + 1)
	if _, err := l.Land("a", "s", "P1"); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
}

func TestRepeatedRequestsAreHarmless(t *testing.T) {
	c := &clock{}
	st := testStation()
	st.Bays = append(st.Bays, domain.Bay{ID: "P2", MaxLengthM: 50, MaxMassT: 500, Collars: []string{"ring"}, HazmatRating: 1})
	st.PassengerCapacity, st.CargoCapacityT = 100, 1000
	l := NewLedger(st, time.Hour, c.now, nil)
	var wg sync.WaitGroup
	var fresh atomic.Int32
	for range 50 {
		wg.Go(func() {
			d, err := l.Reserve(context.Background(), Request{ClearanceID: "a", Ship: testShip("s"), Manifest: cargo})
			if err != nil || d.Reservation == nil {
				t.Errorf("repeat refused: %v", err)
			} else if !d.Replayed {
				fresh.Add(1)
			}
		})
	}
	wg.Wait()
	if fresh.Load() != 1 || len(l.Availability().FreeBays) != 1 {
		t.Fatalf("%d fresh grants, %d bays free", fresh.Load(), len(l.Availability().FreeBays))
	}
	first := l.Occupants()[0]
	c.advance(5 * time.Second)
	if d := reserve(t, l, "a"); !d.Reservation.ExpiresAt.Equal(first.ExpiresAt) {
		t.Error("a repeat must not extend the clearance")
	}
	for i, want := range []bool{false, true} {
		if tr, err := l.Land("a", "s", first.Bay.ID); err != nil || tr.Replayed != want {
			t.Errorf("landing %d: %+v %v", i, tr, err)
		}
	}
	for i, want := range []bool{false, true} {
		if tr, err := l.Depart("a", "s"); err != nil || tr.Replayed != want {
			t.Errorf("departure %d: %+v %v", i, tr, err)
		}
	}
}

func TestForgottenShipsAreReclaimed(t *testing.T) {
	c := &clock{}
	var got []State
	l := NewLedger(testStation(), time.Minute, c.now, func(r Reservation) { got = append(got, r.State) })
	reserve(t, l, "a")
	if _, err := l.Land("a", "s", "P1"); err != nil {
		t.Fatal(err)
	}
	c.advance(time.Minute)
	if len(l.Availability().FreeBays) != 1 || len(got) != 1 || got[0] != StateReclaimed {
		t.Fatalf("released %v", got)
	}
}

func TestMayday(t *testing.T) {
	mayday := func(id string) Request {
		return Request{ClearanceID: id, Ship: testShip("hurt"), Manifest: cargo, Mayday: true}
	}
	t.Run("bumps a reservation", func(t *testing.T) {
		l := NewLedger(testStation(), time.Hour, (&clock{}).now, nil)
		reserve(t, l, "a")
		d, err := l.Reserve(context.Background(), mayday("m"))
		if err != nil || d.Reservation == nil || d.Bumped == nil || d.Bumped.ClearanceID != "a" {
			t.Fatalf("%+v %v", d, err)
		}
		tr, err := l.Land("a", "s", "P1")
		if !errors.Is(err, ErrBumped) || tr.Reservation.BumpedBy.ShipID != "hurt" {
			t.Fatalf("%+v %v", tr, err)
		}
		if d, _ := l.Reserve(context.Background(), mayday("m2")); d.Reservation != nil {
			t.Error("a mayday must not bump another mayday")
		}
	})
	t.Run("never bumps a landed ship", func(t *testing.T) {
		l := NewLedger(testStation(), time.Hour, (&clock{}).now, nil)
		reserve(t, l, "a")
		if _, err := l.Land("a", "s", "P1"); err != nil {
			t.Fatal(err)
		}
		if d, _ := l.Reserve(context.Background(), mayday("m")); d.Reservation != nil || !d.Retryable {
			t.Fatalf("%+v", d)
		}
	})
	t.Run("bumps nobody when it would not help", func(t *testing.T) {
		l := NewLedger(testStation(), time.Hour, (&clock{}).now, nil)
		reserve(t, l, "a")
		q := mayday("m")
		q.Ship.LengthM = 500
		if d, _ := l.Reserve(context.Background(), q); d.Reservation != nil || d.Bumped != nil {
			t.Fatalf("%+v", d)
		}
		if _, err := l.Land("a", "s", "P1"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("racing a landing leaves one ship in the bay", func(t *testing.T) {
		for range 200 {
			l := NewLedger(testStation(), time.Hour, (&clock{}).now, nil)
			reserve(t, l, "a")
			var landErr error
			var d Decision
			var wg sync.WaitGroup
			wg.Go(func() { _, landErr = l.Land("a", "s", "P1") })
			wg.Go(func() { d, _ = l.Reserve(context.Background(), mayday("m")) })
			wg.Wait()
			if (landErr == nil) == (d.Reservation != nil) || len(l.Occupants()) != 1 {
				t.Fatalf("land=%v mayday=%v", landErr, d.Reservation)
			}
		}
	})
}
