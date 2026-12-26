package domain

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"time"
)

type Cargo struct {
	Name   string `json:"name"`
	Hazard int    `json:"hazard"`
}

var Cargoes = []Cargo{{Cryogenics, 1}, {"foodstuffs", 0}, {"machinery", 0}, {"medical", 1}, {"ore", 0}, {"reactor-fuel", 3}}

// Hulls are the ship designs a visitor can charter.
var Hulls = []Ship{
	{Class: "courier", LengthM: 40, DryMassT: 95, Collar: "ring", Crew: 3, CargoCapacityT: 40, PassengerCapacity: 10},
	{Class: "freighter", LengthM: 110, DryMassT: 480, Collar: "universal", Crew: 14, CargoCapacityT: 420, PassengerCapacity: 8},
	{Class: "liner", LengthM: 170, DryMassT: 1100, Collar: "clamp", Crew: 80, CargoCapacityT: 60, PassengerCapacity: 220},
	{Class: "bulk-hauler", LengthM: 240, DryMassT: 1600, Collar: "clamp", Crew: 22, CargoCapacityT: 900},
}

var Firmwares = []string{"4.1.3", FaultyFirmware, FixedFirmware}

// Order is a visitor's request to fly a charter ship.
type Order struct {
	ID         string  `json:"id"`
	Callsign   string  `json:"callsign"`
	Class      string  `json:"class"`
	Alliance   string  `json:"alliance"`
	Firmware   string  `json:"firmware"`
	StationID  string  `json:"station_id"`
	CargoType  string  `json:"cargo_type"`
	CargoMassT float64 `json:"cargo_mass_t"`
	Passengers int     `json:"passengers"`
	Mayday     bool    `json:"mayday"`
}

var callsign = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} '-]{0,23}$`)

func (u *Universe) ValidateOrder(o Order) error {
	st, ok := u.Station(o.StationID)
	hull := slices.IndexFunc(Hulls, func(h Ship) bool { return h.Class == o.Class })
	switch {
	case !callsign.MatchString(o.Callsign):
		return errors.New("callsign must be 1-24 letters, numbers, spaces, hyphens or apostrophes")
	case hull < 0:
		return errors.New("unknown ship class")
	case !ok || st.ScenarioOnly:
		return errors.New("unknown station")
	case o.Alliance != Neutral && !slices.ContainsFunc(u.Alliances, func(a Alliance) bool { return a.ID == o.Alliance }):
		return errors.New("unknown alliance")
	case !slices.Contains(Firmwares, o.Firmware):
		return errors.New("unknown firmware")
	case !slices.ContainsFunc(Cargoes, func(c Cargo) bool { return c.Name == o.CargoType }):
		return errors.New("unknown cargo")
	case !(o.CargoMassT >= 0 && o.CargoMassT <= Hulls[hull].CargoCapacityT):
		return fmt.Errorf("this ship carries up to %v t of cargo", Hulls[hull].CargoCapacityT)
	case o.Passengers < 0 || o.Passengers > Hulls[hull].PassengerCapacity:
		return fmt.Errorf("this ship carries up to %d passengers", Hulls[hull].PassengerCapacity)
	}
	return nil
}

// Build turns a validated order into a ship and manifest.
func (o Order) Build(id, voyageID string) (Ship, Manifest) {
	s := Hulls[slices.IndexFunc(Hulls, func(h Ship) bool { return h.Class == o.Class })]
	s.ID, s.Name, s.Alliance, s.NavFirmware, s.Charter = id, o.Callsign, o.Alliance, o.Firmware, true
	c := Cargoes[slices.IndexFunc(Cargoes, func(c Cargo) bool { return c.Name == o.CargoType })]
	return s, Manifest{VoyageID: voyageID, CargoType: c.Name, HazardClass: c.Hazard, CargoMassT: o.CargoMassT, Passengers: o.Passengers}
}

// Pick returns a random duration in the range.
func (r Range) Pick() time.Duration {
	if r.Max <= r.Min {
		return r.Min
	}
	return r.Min + rand.N(r.Max-r.Min)
}
