package control

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

// SlowBayStation, SlowBay and SlowBayAboveT define the slow clamp incident. Quiet Meridian is always
// lighter than the limit, Ember Crown always heavier, and Copper Heron can be either.
const (
	SlowBayStation = "tollgate"
	SlowBay        = "T2"
	SlowBayAboveT  = 700.0
	LoiterStation  = "kestrel"
)

type incident struct {
	title    string
	briefing string
	targets  []string // one is chosen when the incident starts
	apply    func(target, checkingIn string, d *Directives)
	answer   func(target string) string
}

var incidents = map[string]incident{
	"1": {
		title:    "The audit",
		briefing: "The yearly audit says more cargo is leaving the stations than ever arrived.\nEvery ship filed its manifest. Every clearance was in order.",
		targets:  []string{"copper-heron", "quiet-meridian", "morning-lark", "salt-comet"},
		apply:    func(target, id string, d *Directives) { d.HiddenCargo = d.HiddenCargo || id == target },
		answer: func(target string) string {
			return fmt.Sprintf("%s is a smuggler. It weighs 15-30%% more on landing than its manifest says.\nLook at spacedemo.bay.mass_discrepancy_t on the station's landing spans, by ship.", target)
		},
	},
	"2": {
		title:    "The slow dock",
		briefing: "Crews complain that landing sometimes takes seconds longer than it should.\nThe average landing time looks fine.",
		targets:  []string{SlowBay},
		apply: func(target, id string, d *Directives) {
			if id == SlowBayStation {
				d.SlowBay, d.SlowAboveT = target, SlowBayAboveT
			}
		},
		answer: func(target string) string {
			return fmt.Sprintf("Bay %s at %s has worn clamps. They struggle only with ships heavier than about %.0f t.\nLook at spacedemo.bay.clamp.duration_s against bay and measured mass.", target, SlowBayStation, SlowBayAboveT)
		},
	},
	"3": {
		title:    "The queue",
		briefing: "Freeport Kestrel is turning ships away. Traffic is normal and nothing has failed.",
		targets:  []string{"tidewalker", "ember-crown"},
		apply: func(target, id string, d *Directives) {
			if id == target {
				d.LoiterAt = LoiterStation
			}
		},
		answer: func(target string) string {
			return fmt.Sprintf("%s keeps returning to %s and overstaying in its largest bay. The ships being denied did nothing wrong.\nLook at spacedemo.station.longest_stay.* on the denied reservation spans.", target, LoiterStation)
		},
	},
}

func (s *Server) startIncident(name string) (string, error) {
	random := name == "random"
	if random {
		names := []string{"1", "2", "3"}
		name = names[rand.IntN(len(names))]
	}
	in, ok := incidents[name]
	if !ok {
		return "", fmt.Errorf("choose incident 1, 2, 3 or random")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if random {
		clear(s.active)
	}
	s.active[name] = in.targets[rand.IntN(len(in.targets))]
	if random {
		return "Something is wrong out there. Find it in the telemetry.\nGive it a few minutes to show, and run `task incident:reveal` when you want the answer.", nil
	}
	return in.title + "\n\n" + in.briefing, nil
}

func (s *Server) reveal() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.active) == 0 {
		return "No incident is active."
	}
	var out []string
	for _, name := range []string{"1", "2", "3"} {
		if target, ok := s.active[name]; ok {
			out = append(out, incidents[name].title+": "+incidents[name].answer(target))
		}
	}
	return strings.Join(out, "\n\n")
}
