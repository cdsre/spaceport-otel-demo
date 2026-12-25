package domain

import (
	"slices"
	"testing"
)

func station() Station {
	return Station{ID: "st", Alliance: Neutral, PassengerCapacity: 100, CargoCapacityT: 500, Bays: []Bay{
		{ID: "big", MaxLengthM: 200, MaxMassT: 2000, Collars: []string{"universal"}, HazmatRating: 0},
		{ID: "small", MaxLengthM: 60, MaxMassT: 1000, Collars: []string{"universal", "ring"}, HazmatRating: 3},
	}}
}

func ship() Ship {
	return Ship{ID: "s", Alliance: Neutral, LengthM: 50, DryMassT: 100, Collar: "universal", Crew: 5}
}

func empty(st Station) Availability {
	return Availability{FreeBays: st.Bays, PassengersLeft: st.PassengerCapacity, CargoLeftT: st.CargoCapacityT}
}

func TestAlliance(t *testing.T) {
	for _, c := range []struct {
		ship, station string
		want          bool
	}{
		{"helion", Neutral, true}, {Neutral, Neutral, true}, {"helion", "helion", true},
		{"meridian", "helion", false}, {Neutral, "helion", false},
	} {
		if got := CheckAlliance(Ship{Alliance: c.ship}, Station{Alliance: c.station}).Passed; got != c.want {
			t.Errorf("%s at %s: got %v", c.ship, c.station, got)
		}
	}
}

func TestPicksSmallestFittingBay(t *testing.T) {
	a := Assess(ship(), Manifest{}, station(), empty(station()))
	if a.Bay == nil || a.Bay.ID != "small" {
		t.Fatalf("got %+v", a)
	}
}

func TestDenials(t *testing.T) {
	st := station()
	for name, c := range map[string]struct {
		ship  func(*Ship)
		m     Manifest
		av    func(*Availability)
		want  []Reason
		retry bool
	}{
		"long":               {ship: func(s *Ship) { s.LengthM = 201 }, want: []Reason{ReasonTooLong}},
		"heavy":              {ship: func(s *Ship) { s.DryMassT = 3000 }, want: []Reason{ReasonTooHeavy}},
		"collar":             {ship: func(s *Ship) { s.Collar = "claw" }, want: []Reason{ReasonCollar}},
		"hazmat":             {m: Manifest{HazardClass: 4}, want: []Reason{ReasonHazmat}},
		"no single bay":      {ship: func(s *Ship) { s.LengthM = 100 }, m: Manifest{HazardClass: 2}, want: []Reason{ReasonNoCompatibleBay}},
		"full":               {av: func(a *Availability) { a.FreeBays = nil }, want: []Reason{ReasonStationFull}, retry: true},
		"passengers now":     {m: Manifest{Passengers: 50}, av: func(a *Availability) { a.PassengersLeft = 49 }, want: []Reason{ReasonPassengers}, retry: true},
		"passengers ever":    {m: Manifest{Passengers: 101}, want: []Reason{ReasonPassengers}},
		"cargo now":          {m: Manifest{CargoMassT: 50}, av: func(a *Availability) { a.CargoLeftT = 49 }, want: []Reason{ReasonCargo}, retry: true},
		"cargo ever":         {m: Manifest{CargoMassT: 501}, want: []Reason{ReasonCargo}},
		"all, permanent 1st": {ship: func(s *Ship) { s.LengthM = 999 }, m: Manifest{Passengers: 50}, av: func(a *Availability) { a.PassengersLeft = 0 }, want: []Reason{ReasonTooLong, ReasonPassengers}},
	} {
		t.Run(name, func(t *testing.T) {
			s, av := ship(), empty(st)
			if c.ship != nil {
				c.ship(&s)
			}
			if c.av != nil {
				c.av(&av)
			}
			a := Assess(s, c.m, st, av)
			if !slices.Equal(a.Reasons, c.want) || a.Retryable != c.retry || a.Bay != nil {
				t.Errorf("got reasons=%v retryable=%v bay=%v", a.Reasons, a.Retryable, a.Bay)
			}
			if len(a.Checks) != 7 {
				t.Errorf("every check must be reported, got %d", len(a.Checks))
			}
		})
	}
}

func TestGrossMassCountsPeopleAndCargo(t *testing.T) {
	if got := GrossMassT(ship(), Manifest{CargoMassT: 10, Passengers: 5}); got != 111 {
		t.Fatal(got)
	}
}

func TestShippedUniverseLoads(t *testing.T) {
	u, err := LoadUniverse("../../config/universe.yaml", 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := u.Station("pinhole"); s.ClearanceTTL.Seconds() != 5 {
		t.Fatalf("scale not applied: %v", s.ClearanceTTL)
	}
}
