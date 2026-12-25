package domain

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

type Range struct {
	Min time.Duration `yaml:"min"`
	Max time.Duration `yaml:"max"`
}

type Timings struct {
	Approach     Range `yaml:"approach"`
	SlowApproach Range `yaml:"slow_approach"`
	Transit      Range `yaml:"transit"`
	Refuelling   Range `yaml:"refuelling"`
	Inspection   Range `yaml:"inspection"`
	Clamping     Range `yaml:"clamping"`
	SlowClamping Range `yaml:"slow_clamping"`
	Loiter       Range `yaml:"loiter"`
	StormDelay   Range `yaml:"storm_delay"`
	// StormSilence is how long a sender waits before giving up on a lost message.
	StormSilence time.Duration `yaml:"storm_silence"`
	// MaxStay frees a bay whose ship never reported leaving.
	MaxStay time.Duration `yaml:"max_stay"`
}

type Alliance struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
}

type Universe struct {
	Inspectors int        `yaml:"inspectors"`
	Timings    Timings    `yaml:"timings"`
	Alliances  []Alliance `yaml:"alliances"`
	Stations   []Station  `yaml:"stations"`
	Ships      []Ship     `yaml:"ships"`
}

// LoadUniverse reads the config and multiplies every duration by scale.
func LoadUniverse(path string, scale float64) (*Universe, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var u Universe
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&u); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if !(scale > 0) {
		return nil, errors.New("time scale must be positive")
	}
	mul := func(d *time.Duration) { *d = time.Duration(float64(*d) * scale) }
	t := &u.Timings
	mul(&t.StormSilence)
	mul(&t.MaxStay)
	for _, r := range []*Range{&t.Approach, &t.SlowApproach, &t.Transit, &t.Refuelling, &t.Inspection,
		&t.Clamping, &t.SlowClamping, &t.Loiter, &t.StormDelay} {
		mul(&r.Min)
		mul(&r.Max)
	}
	for i := range u.Stations {
		mul(&u.Stations[i].ClearanceTTL)
	}
	return &u, u.validate()
}

func (u *Universe) validate() error {
	if u.Inspectors < 1 || u.Timings.MaxStay <= u.Timings.Loiter.Max {
		return errors.New("inspectors must be positive and max_stay longer than loiter")
	}
	alliances := map[string]bool{Neutral: true}
	for _, a := range u.Alliances {
		alliances[a.ID] = true
	}
	seen := map[string]bool{}
	for _, s := range u.Stations {
		if s.ID == "" || seen[s.ID] {
			return fmt.Errorf("station id %q is empty or duplicated", s.ID)
		}
		seen[s.ID] = true
		if !alliances[s.Alliance] {
			return fmt.Errorf("station %s: unknown alliance %q", s.ID, s.Alliance)
		}
		if s.URL == "" || s.ClearanceTTL <= 0 || len(s.Bays) == 0 {
			return fmt.Errorf("station %s: url, clearance_ttl and bays are required", s.ID)
		}
		bays := map[string]bool{}
		for _, b := range s.Bays {
			if b.ID == "" || bays[b.ID] {
				return fmt.Errorf("station %s: bay id %q is empty or duplicated", s.ID, b.ID)
			}
			bays[b.ID] = true
		}
	}
	for _, s := range u.Ships {
		if seen[s.ID] {
			return fmt.Errorf("id %q is duplicated", s.ID)
		}
		seen[s.ID] = true
		if !alliances[s.Alliance] {
			return fmt.Errorf("ship %s: unknown alliance %q", s.ID, s.Alliance)
		}
		if err := Validate(s, Manifest{VoyageID: "config"}); err != nil {
			return fmt.Errorf("ship %q: %w", s.ID, err)
		}
	}
	return nil
}

func (u *Universe) Station(id string) (Station, bool) {
	for _, s := range u.Stations {
		if s.ID == id {
			return s, true
		}
	}
	return Station{}, false
}

func (u *Universe) Ship(id string) (Ship, bool) {
	for _, s := range u.Ships {
		if s.ID == id {
			return s, true
		}
	}
	return Ship{}, false
}
