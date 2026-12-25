package domain

import (
	"fmt"
	"strings"
)

// Explain says in one sentence why clearance was denied, using the numbers behind each failed check.
func Explain(reasons []Reason, checks []Check) string {
	by := map[string]Check{}
	for _, c := range checks {
		by[c.Name] = c
	}
	var parts []string
	for _, r := range reasons {
		text := strings.ReplaceAll(string(r), "_", " ")
		switch r {
		case ReasonAlliance:
			text = fmt.Sprintf("this station only accepts %v ships and this ship is %v", by["alliance"].Required, by["alliance"].Limit)
		case ReasonTooLong:
			text = fmt.Sprintf("the ship is %v m long and the longest bay takes %v m", by["length"].Required, by["length"].Limit)
		case ReasonTooHeavy:
			text = fmt.Sprintf("the ship weighs %.0f t and the strongest bay takes %.0f t", by["mass"].Required, by["mass"].Limit)
		case ReasonCollar:
			text = fmt.Sprintf("no bay has a %v docking collar", by["collar"].Required)
		case ReasonHazmat:
			text = fmt.Sprintf("the cargo is hazard class %v and the best bay is rated %v", by["hazmat"].Required, by["hazmat"].Limit)
		case ReasonNoCompatibleBay:
			text = "no single bay meets every requirement"
		case ReasonStationFull:
			text = "every bay that fits this ship is taken"
		case ReasonPassengers:
			text = fmt.Sprintf("there are %v passengers and room for %v", by["passengers"].Required, by["passengers"].Limit)
		case ReasonCargo:
			text = fmt.Sprintf("there is %v t of cargo and room for %v t", by["cargo"].Required, by["cargo"].Limit)
		}
		parts = append(parts, text)
	}
	return "Denied clearance: " + strings.Join(parts, "; ")
}
