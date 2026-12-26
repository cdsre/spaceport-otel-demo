package control

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
)

// SlowBayStation, SlowBay and SlowBayAboveT define the slow clamp incident. Quiet Meridian is always
// lighter than the limit, Ember Crown always heavier, and Copper Heron can be either.
const (
	SlowBayStation = "tollgate"
	SlowBay        = "T2"
	SlowBayAboveT  = 700.0
	LoiterStation  = "kestrel"

	CustomsID = "customs"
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
			return fmt.Sprintf("%s is a smuggler. It weighs 15-30%% more on landing than its manifest says.\nThe trail: declared and measured mass disagree on some landings. Split the difference by ship.", target)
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
			return fmt.Sprintf("Bay %s at %s has worn clamps. They struggle only with ships heavier than about %.0f t.\nThe trail: landings fall into a fast band and a slow one. The slow ones share a bay, but only the heavy landings there are slow.", target, SlowBayStation, SlowBayAboveT)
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
			return fmt.Sprintf("%s keeps returning to %s and overstaying in its largest bay. The ships being denied did nothing wrong.\nThe trail: the denied ships vary, but the ship that has been in a bay longest does not.", target, LoiterStation)
		},
	},
	"4": {
		title:    "The long inspection",
		briefing: "Ships complain that turnarounds sometimes drag on. It is not any one station.\nStation staff blame hazardous cargo.",
		targets:  []string{"inspector-1", "inspector-2"},
		apply: func(target, id string, d *Directives) {
			if id == CustomsID {
				d.SlowInspector = target
			}
		},
		answer: func(target string) string {
			return fmt.Sprintf("%s takes far longer than the other inspectors, whatever the cargo.\nThe trail: slow turnarounds are held up by customs. Hazardous cargo does take longer, but not this long. The slowest inspections share an inspector.", target)
		},
	},
	"5": {
		title:    "The echo",
		briefing: "The Port Authority is handling more requests than the traffic explains. There are no extra ships and nothing is failing.",
		targets:  []string{"morning-lark", "salt-comet", "quiet-meridian"},
		apply:    func(target, id string, d *Directives) { d.Echo = d.Echo || id == target },
		answer: func(target string) string {
			return fmt.Sprintf("%s has a faulty radio that repeats every granted clearance request four times.\nThe trail: requests outnumber clearances. Count both by ship, or open one of its traces and see the repeats.", target)
		},
	},
	"6": {
		title:    "The slow creep",
		briefing: "Getting a clearance used to be instant. It has been getting slower ever since.",
		targets:  []string{"kestrel", "tollgate", "bastion", "anchorage"},
		apply:    func(target, id string, d *Directives) { d.RegistryLeak = d.RegistryLeak || id == target },
		answer: func(target string) string {
			return fmt.Sprintf("The clearance registry at %s never forgets an entry, so every lookup takes longer than the last.\nThe trail: clearance time climbs steadily instead of splitting into bands. It is one station, and its registry grows in step.", target)
		},
	},
	"7": {
		title:    "The easy customs",
		briefing: "Contraband is turning up on the stations. Customs says every ship was inspected and cleared.",
		targets:  []string{"meridian", "helion"},
		apply: func(target, id string, d *Directives) {
			if id == CustomsID {
				d.LaxInspector, d.LaxAlliance = "inspector-3", target
			}
		},
		answer: func(target string) string {
			return fmt.Sprintf("inspector-3 waves %s ships through without looking.\nThe trail: some inspections are impossibly short. They share an inspector, but that inspector is thorough with everyone else.", target)
		},
	},
	"8": {
		title:    "The empty tanks",
		briefing: "Some ships are leaving without a full load of fuel.",
		targets:  []string{"kestrel", "anchorage"},
		apply:    func(target, id string, d *Directives) { d.PumpFault = d.PumpFault || id == target },
		answer: func(target string) string {
			return fmt.Sprintf("The fuel pumps at %s cut out for any cargo with a hazard class of 1 or more.\nThe trail: refuelling errors are all at one station, across several cargo types. What those cargoes share is their hazard class.", target)
		},
	},
}

func incidentNames() []string { return slices.Sorted(maps.Keys(incidents)) }

func (s *Server) startIncident(name string) (string, error) {
	random := name == "random"
	if random {
		names := incidentNames()
		name = names[rand.IntN(len(names))]
	}
	in, ok := incidents[name]
	if !ok {
		return "", fmt.Errorf("choose an incident from 1 to %d, or random", len(incidents))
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
	for _, name := range incidentNames() {
		if target, ok := s.active[name]; ok {
			out = append(out, incidents[name].title+": "+incidents[name].answer(target))
		}
	}
	return strings.Join(out, "\n\n")
}
