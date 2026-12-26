// Package control runs traffic control: the live map, charter orders, and the demo's
// weather, firmware and incidents. Ships and stations check in with it and carry on without it.
package control

import (
	"time"

	"spaceport/internal/domain"
)

const (
	Storm = "storm"
	Clear = "clear"
)

// Status is what a ship, station or customs reports about itself.
type Status struct {
	ID   string `json:"id"`
	Role string `json:"role"` // ship, station or customs

	Name         string     `json:"name"`
	Class        string     `json:"class,omitempty"`
	Alliance     string     `json:"alliance"`
	Phase        string     `json:"phase,omitempty"`
	StationID    string     `json:"station_id,omitempty"`
	BayID        string     `json:"bay_id,omitempty"`
	PhaseSince   time.Time  `json:"phase_since,omitzero"`
	PhaseSeconds float64    `json:"phase_s,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	Mayday       bool       `json:"mayday,omitempty"`
	TraceID      string     `json:"trace_id,omitempty"` // latest trace
	LastOutcome  string     `json:"last_outcome,omitempty"`

	Bays []BayStatus `json:"bays,omitempty"`
}

type BayStatus struct {
	ID    string `json:"id"`
	Ship  string `json:"ship,omitempty"`
	State string `json:"state"` // free, reserved or landed
}

// Flight is the progress of one charter order.
type Flight struct {
	OrderID string   `json:"order_id"`
	State   string   `json:"state"` // queued, flying or done
	Ahead   int      `json:"ahead,omitempty"`
	Outcome string   `json:"outcome,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
	TraceID string   `json:"trace_id,omitempty"`
}

type CheckIn struct {
	Status Status  `json:"status"`
	Flight *Flight `json:"flight,omitempty"`
}

// Directives are the conditions one ship, station or customs should simulate.
type Directives struct {
	Weather     string        `json:"weather,omitempty"`
	Firmware    string        `json:"firmware,omitempty"`
	HiddenCargo bool          `json:"hidden_cargo,omitempty"`
	LoiterAt    string        `json:"loiter_at,omitempty"`
	SlowBay     string        `json:"slow_bay,omitempty"`
	SlowAboveT  float64       `json:"slow_above_t,omitempty"`
	Order       *domain.Order `json:"order,omitempty"`

	SlowInspector string `json:"slow_inspector,omitempty"`
	LaxInspector  string `json:"lax_inspector,omitempty"`
	LaxAlliance   string `json:"lax_alliance,omitempty"`
	Echo          bool   `json:"echo,omitempty"`
	RegistryLeak  bool   `json:"registry_leak,omitempty"`
	PumpFault     bool   `json:"pump_fault,omitempty"`
}
