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
	d, err := l.Reserve(context.Background(), id, testShip("s"), cargo, 1)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLastBayHasOneWinner(t *testing.T) {
	c := &clock{}
	l := NewLedger(testStation(), c.now, nil)
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			d, err := l.Reserve(context.Background(), fmt.Sprint(i), testShip("s"), domain.Manifest{VoyageID: "v"}, 1)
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
		l := NewLedger(testStation(), c.now, func(Reservation) { expired++ })
		reserve(t, l, "a")
		c.advance(tc.after)
		if _, _, err := l.Land("a", "s", "P1"); !errors.Is(err, tc.want) {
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
			l := NewLedger(testStation(), c.now, nil)
			reserve(t, l, "a")
			if d := reserve(t, l, "b"); d.Reservation != nil || !d.Retryable {
				t.Fatalf("second ship should be told to retry: %+v", d)
			}
			if how == "expiry" {
				c.advance(10 * time.Second)
			} else {
				if _, _, err := l.Land("a", "s", "P1"); err != nil {
					t.Fatal(err)
				}
				c.advance(time.Hour)
				if len(l.Availability().FreeBays) != 0 {
					t.Fatal("a landed ship keeps its bay past the clearance deadline")
				}
				if _, _, err := l.Depart("a", "s"); err != nil {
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
	l := NewLedger(testStation(), c.now, nil)
	reserve(t, l, "a")
	check := func(what string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("%s: got %v want %v", what, err, want)
		}
	}
	_, _, err := l.Land("nope", "s", "P1")
	check("unknown", err, ErrUnknown)
	_, _, err = l.Land("a", "other", "P1")
	check("wrong ship", err, ErrWrongShip)
	_, _, err = l.Land("a", "s", "P9")
	check("wrong bay", err, ErrWrongBay)
	_, _, err = l.Depart("a", "s")
	check("depart before landing", err, ErrState)
	_, err = l.Reserve(context.Background(), "a", testShip("s"), cargo, 1)
	check("duplicate", err, ErrDuplicate)
	_, _, err = l.Land("a", "s", "P1")
	check("correct bay after a wrong one", err, nil)
	_, _, err = l.Land("a", "s", "P1")
	check("landing twice", err, ErrState)
}

func TestFinishedReservationsArePurged(t *testing.T) {
	c := &clock{}
	l := NewLedger(testStation(), c.now, nil)
	reserve(t, l, "a")
	c.advance(10 * time.Second)
	l.Availability()
	c.advance(finishedRetention + 1)
	if _, _, err := l.Land("a", "s", "P1"); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
}
