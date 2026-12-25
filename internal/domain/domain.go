// Package domain holds the spaceport rules: who may dock, and where they fit.
package domain

import (
	"errors"
	"slices"
	"time"
)

const Neutral = "neutral"

type Ship struct {
	ID                string  `yaml:"id" json:"id"`
	Name              string  `yaml:"name" json:"name"`
	Class             string  `yaml:"class" json:"class"`
	Alliance          string  `yaml:"alliance" json:"alliance"`
	LengthM           float64 `yaml:"length_m" json:"length_m"`
	DryMassT          float64 `yaml:"dry_mass_t" json:"dry_mass_t"`
	Collar            string  `yaml:"collar" json:"collar"`
	Crew              int     `yaml:"crew" json:"crew"`
	NavFirmware       string  `yaml:"nav_firmware" json:"nav_firmware"`
	CargoCapacityT    float64 `yaml:"cargo_capacity_t" json:"cargo_capacity_t"`
	PassengerCapacity int     `yaml:"passenger_capacity" json:"passenger_capacity"`
	ScenarioOnly      bool    `yaml:"scenario_only" json:"-"`
	Charter           bool    `yaml:"charter" json:"-"` // flown to order from the map
}

// Autonomous ships plan their own voyages.
func (s Ship) Autonomous() bool { return !s.ScenarioOnly && !s.Charter }

type Manifest struct {
	VoyageID    string  `json:"voyage_id"`
	CargoType   string  `json:"cargo_type"`
	CargoMassT  float64 `json:"cargo_mass_t"`
	HazardClass int     `json:"hazard_class"`
	Passengers  int     `json:"passengers"`
}

type Bay struct {
	ID           string   `yaml:"id" json:"id"`
	MaxLengthM   float64  `yaml:"max_length_m" json:"max_length_m"`
	MaxMassT     float64  `yaml:"max_mass_t" json:"max_mass_t"`
	Collars      []string `yaml:"collars" json:"collars"`
	HazmatRating int      `yaml:"hazmat_rating" json:"hazmat_rating"`
}

type Station struct {
	ID                string        `yaml:"id"`
	Name              string        `yaml:"name"`
	Kind              string        `yaml:"kind"`
	Alliance          string        `yaml:"alliance"`
	URL               string        `yaml:"url"`
	ClearanceTTL      time.Duration `yaml:"clearance_ttl"`
	PassengerCapacity int           `yaml:"passenger_capacity"`
	CargoCapacityT    float64       `yaml:"cargo_capacity_t"`
	Bays              []Bay         `yaml:"bays"`
	ScenarioOnly      bool          `yaml:"scenario_only"`
	X                 float64       `yaml:"x"` // map position, 0-100
	Y                 float64       `yaml:"y"`
}

// GrossMassT is the mass a bay has to support, allowing 0.1 t per person.
func GrossMassT(s Ship, m Manifest) float64 {
	return s.DryMassT + m.CargoMassT + 0.1*float64(s.Crew+m.Passengers)
}

func Validate(s Ship, m Manifest) error {
	switch {
	case s.ID == "":
		return errors.New("ship.id is required")
	case s.Alliance == "":
		return errors.New("ship.alliance is required")
	case s.Collar == "":
		return errors.New("ship.collar is required")
	case !(s.LengthM > 0) || !(s.DryMassT > 0):
		return errors.New("ship length and dry mass must be positive")
	case m.VoyageID == "":
		return errors.New("manifest.voyage_id is required")
	case m.CargoMassT < 0 || m.Passengers < 0 || m.HazardClass < 0 || s.Crew < 0:
		return errors.New("crew and manifest quantities must not be negative")
	}
	return nil
}

// Reason is a low-cardinality denial code.
type Reason string

const (
	ReasonAlliance        Reason = "alliance_mismatch"
	ReasonTooLong         Reason = "ship_too_long"
	ReasonTooHeavy        Reason = "ship_too_heavy"
	ReasonCollar          Reason = "collar_incompatible"
	ReasonHazmat          Reason = "hazmat_not_rated"
	ReasonNoCompatibleBay Reason = "no_compatible_bay"
	ReasonStationFull     Reason = "station_full"
	ReasonPassengers      Reason = "passenger_capacity"
	ReasonCargo           Reason = "cargo_capacity"
)

// Check is one rule's outcome: what the ship required against what was on offer.
type Check struct {
	Name     string `json:"name"`
	Passed   bool   `json:"passed"`
	Required any    `json:"required"`
	Limit    any    `json:"limit"`
}

// Assessment is the result of every rule, including those after a failure.
type Assessment struct {
	Checks    []Check
	Reasons   []Reason // permanent reasons first
	Retryable bool     // true when every reason can clear with time
	Bay       *Bay     // chosen bay, nil when denied
}

func CheckAlliance(s Ship, st Station) Check {
	return Check{
		Name:     "alliance",
		Passed:   st.Alliance == Neutral || st.Alliance == s.Alliance,
		Required: st.Alliance,
		Limit:    s.Alliance,
	}
}

// Availability is what a station has left at the moment of a decision.
type Availability struct {
	FreeBays       []Bay
	PassengersLeft int
	CargoLeftT     float64
}

// Assess runs every capacity rule and picks the smallest free bay that fits.
func Assess(s Ship, m Manifest, st Station, av Availability) Assessment {
	mass := GrossMassT(s, m)
	var maxLen, maxMass float64
	var maxHaz int
	var collars []string
	for _, b := range st.Bays {
		maxLen, maxMass, maxHaz = max(maxLen, b.MaxLengthM), max(maxMass, b.MaxMassT), max(maxHaz, b.HazmatRating)
		for _, c := range b.Collars {
			if !slices.Contains(collars, c) {
				collars = append(collars, c)
			}
		}
	}
	fits := func(b Bay) bool {
		return s.LengthM <= b.MaxLengthM && mass <= b.MaxMassT &&
			slices.Contains(b.Collars, s.Collar) && m.HazardClass <= b.HazmatRating
	}
	var free []Bay
	for _, b := range av.FreeBays {
		if fits(b) {
			free = append(free, b)
		}
	}

	var a Assessment
	var permanent, temporary []Reason
	check := func(name string, passed bool, required, limit any, r Reason, canClear bool) bool {
		a.Checks = append(a.Checks, Check{name, passed, required, limit})
		if !passed && canClear {
			temporary = append(temporary, r)
		} else if !passed {
			permanent = append(permanent, r)
		}
		return passed
	}
	okLen := check("length", s.LengthM <= maxLen, s.LengthM, maxLen, ReasonTooLong, false)
	okMass := check("mass", mass <= maxMass, mass, maxMass, ReasonTooHeavy, false)
	okCollar := check("collar", slices.Contains(collars, s.Collar), s.Collar, collars, ReasonCollar, false)
	okHaz := check("hazmat", m.HazardClass <= maxHaz, m.HazardClass, maxHaz, ReasonHazmat, false)

	compatible := slices.ContainsFunc(st.Bays, fits)
	bayReason := ReasonStationFull
	if !compatible {
		bayReason = ReasonNoCompatibleBay
	}
	bayOK := len(free) > 0
	a.Checks = append(a.Checks, Check{"bay", bayOK, 1, len(free)})
	switch {
	case bayOK:
	case compatible:
		temporary = append(temporary, bayReason)
	case okLen && okMass && okCollar && okHaz:
		permanent = append(permanent, bayReason)
	}
	check("passengers", m.Passengers <= av.PassengersLeft, m.Passengers, av.PassengersLeft,
		ReasonPassengers, m.Passengers <= st.PassengerCapacity)
	check("cargo", m.CargoMassT <= av.CargoLeftT, m.CargoMassT, av.CargoLeftT,
		ReasonCargo, m.CargoMassT <= st.CargoCapacityT)

	a.Reasons = append(permanent, temporary...)
	a.Retryable = len(permanent) == 0 && len(temporary) > 0
	if len(a.Reasons) == 0 {
		best := slices.MinFunc(free, func(x, y Bay) int {
			if x.MaxLengthM != y.MaxLengthM {
				return int(x.MaxLengthM*1000 - y.MaxLengthM*1000)
			}
			return int(x.MaxMassT*1000 - y.MaxMassT*1000)
		})
		a.Bay = &best
	}
	return a
}
