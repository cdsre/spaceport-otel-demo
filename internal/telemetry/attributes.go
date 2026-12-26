package telemetry

import (
	"fmt"

	"spaceport/internal/domain"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

// ErrorType is a low-cardinality code for what went wrong.
const ErrorType = semconv.ErrorTypeKey

// Attribute keys that are not part of the OpenTelemetry semantic conventions.
// All of them live in the spacedemo namespace.
const (
	StationID          = attribute.Key("spacedemo.station.id")
	VoyageID           = attribute.Key("spacedemo.voyage.id")
	AttemptNumber      = attribute.Key("spacedemo.attempt.number")
	ClearanceID        = attribute.Key("spacedemo.clearance.id")
	Decision           = attribute.Key("spacedemo.clearance.decision")
	DenialReason       = attribute.Key("spacedemo.clearance.denial.reason")
	DenialReasons      = attribute.Key("spacedemo.clearance.denial.reasons")
	Retryable          = attribute.Key("spacedemo.clearance.retryable")
	TTL                = attribute.Key("spacedemo.clearance.ttl_s")
	Remaining          = attribute.Key("spacedemo.clearance.remaining_s")
	LandingResult      = attribute.Key("spacedemo.landing.result")
	DepartureResult    = attribute.Key("spacedemo.departure.result")
	BayRequested       = attribute.Key("spacedemo.bay.requested_id")
	BaysFree           = attribute.Key("spacedemo.station.bays.free")
	PassengersLeft     = attribute.Key("spacedemo.station.passengers.available")
	CargoLeft          = attribute.Key("spacedemo.station.cargo.available_t")
	DockingStatus      = attribute.Key("spacedemo.docking.status")
	DockingReason      = attribute.Key("spacedemo.docking.reason")
	DockingDescription = attribute.Key("spacedemo.docking.description")
	DockingDuration    = attribute.Key("spacedemo.docking.duration_s")
	ApproachDuration   = attribute.Key("spacedemo.approach.duration_s")
	Corrections        = attribute.Key("spacedemo.approach.course_corrections")
	DockedDuration     = attribute.Key("spacedemo.docked.duration_s")

	Mayday           = attribute.Key("spacedemo.mayday")
	AllianceOverride = attribute.Key("spacedemo.clearance.alliance_override")
	BumpedClearance  = attribute.Key("spacedemo.clearance.bumped.clearance_id")
	BumpedShip       = attribute.Key("spacedemo.clearance.bumped.ship_id")
	BumpedByShip     = attribute.Key("spacedemo.clearance.bumped_by.ship_id")
	Replayed         = attribute.Key("spacedemo.request.replayed")
	Weather          = attribute.Key("spacedemo.weather")
	Resends          = attribute.Key("spacedemo.comms.resends")

	RegistryEntries = attribute.Key("spacedemo.station.registry.entries")
	RegistryLookup  = attribute.Key("spacedemo.station.registry.lookup.duration_s")
	Occupants       = attribute.Key("spacedemo.station.occupants")
	LongestStayShip = attribute.Key("spacedemo.station.longest_stay.ship_id")
	LongestStay     = attribute.Key("spacedemo.station.longest_stay.duration_s")

	ClampDuration   = attribute.Key("spacedemo.bay.clamp.duration_s")
	MeasuredMass    = attribute.Key("spacedemo.bay.measured_mass_t")
	MassDiscrepancy = attribute.Key("spacedemo.bay.mass_discrepancy_t")

	HeldUpBy          = attribute.Key("spacedemo.turnaround.held_up_by")
	TurnaroundTime    = attribute.Key("spacedemo.turnaround.duration_s")
	RefuelResult      = attribute.Key("spacedemo.refuelling.result")
	RefuelTime        = attribute.Key("spacedemo.turnaround.refuelling.duration_s")
	CustomsTime       = attribute.Key("spacedemo.turnaround.customs.duration_s")
	CustomsResult     = attribute.Key("spacedemo.customs.result")
	CustomsQueueTime  = attribute.Key("spacedemo.customs.queue.duration_s")
	CustomsQueueAhead = attribute.Key("spacedemo.customs.queue.ahead")
	InspectorID       = attribute.Key("spacedemo.customs.inspector.id")
	InspectionTime    = attribute.Key("spacedemo.customs.inspection.duration_s")
)

func Ship(s domain.Ship) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("spacedemo.ship.id", s.ID),
		attribute.String("spacedemo.ship.name", s.Name),
		attribute.String("spacedemo.ship.class", s.Class),
		attribute.String("spacedemo.ship.alliance", s.Alliance),
		attribute.Float64("spacedemo.ship.length_m", s.LengthM),
		attribute.Float64("spacedemo.ship.dry_mass_t", s.DryMassT),
		attribute.String("spacedemo.ship.collar", s.Collar),
		attribute.Int("spacedemo.ship.crew", s.Crew),
		attribute.String("spacedemo.ship.nav_firmware", s.NavFirmware),
	}
}

func Manifest(s domain.Ship, m domain.Manifest) []attribute.KeyValue {
	return []attribute.KeyValue{
		VoyageID.String(m.VoyageID),
		attribute.String("spacedemo.manifest.cargo.type", m.CargoType),
		attribute.Float64("spacedemo.manifest.cargo.mass_t", m.CargoMassT),
		attribute.Int("spacedemo.manifest.hazard_class", m.HazardClass),
		attribute.Int("spacedemo.manifest.passengers", m.Passengers),
		attribute.Float64("spacedemo.manifest.gross_mass_t", domain.GrossMassT(s, m)),
	}
}

func Station(s domain.Station) []attribute.KeyValue {
	return []attribute.KeyValue{
		StationID.String(s.ID),
		attribute.String("spacedemo.station.name", s.Name),
		attribute.String("spacedemo.station.kind", s.Kind),
		attribute.String("spacedemo.station.alliance", s.Alliance),
		attribute.Int("spacedemo.station.bays.total", len(s.Bays)),
		attribute.Int("spacedemo.station.passengers.capacity", s.PassengerCapacity),
		attribute.Float64("spacedemo.station.cargo.capacity_t", s.CargoCapacityT),
	}
}

func Bay(b domain.Bay) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("spacedemo.bay.id", b.ID),
		attribute.Float64("spacedemo.bay.max_length_m", b.MaxLengthM),
		attribute.Float64("spacedemo.bay.max_mass_t", b.MaxMassT),
		attribute.StringSlice("spacedemo.bay.collars", b.Collars),
		attribute.Int("spacedemo.bay.hazmat_rating", b.HazmatRating),
	}
}

func Checks(checks []domain.Check) []attribute.KeyValue {
	var out []attribute.KeyValue
	for _, c := range checks {
		p := "spacedemo.check." + c.Name
		out = append(out, attribute.Bool(p+".passed", c.Passed), value(p+".required", c.Required), value(p+".limit", c.Limit))
	}
	return out
}

func Denial(reasons []domain.Reason, retryable bool) []attribute.KeyValue {
	if len(reasons) == 0 {
		return nil
	}
	all := make([]string, len(reasons))
	for i, r := range reasons {
		all[i] = string(r)
	}
	return []attribute.KeyValue{DenialReason.String(all[0]), DenialReasons.StringSlice(all), Retryable.Bool(retryable)}
}

// value keeps one type per key: numbers are always floats, including after a JSON round trip.
func value(key string, v any) attribute.KeyValue {
	switch v := v.(type) {
	case int:
		return attribute.Float64(key, float64(v))
	case float64:
		return attribute.Float64(key, v)
	case string:
		return attribute.String(key, v)
	case []string:
		return attribute.StringSlice(key, v)
	case []any:
		s := make([]string, len(v))
		for i := range v {
			s[i] = fmt.Sprint(v[i])
		}
		return attribute.StringSlice(key, s)
	}
	return attribute.String(key, fmt.Sprint(v))
}

// Docking is the short answer to "what happened to this ship?". The status and reason are fixed codes
// for grouping, and the description is for people. reason is empty when nothing went wrong.
func Docking(status, reason, description string) []attribute.KeyValue {
	out := []attribute.KeyValue{DockingStatus.String(status), DockingDescription.String(description)}
	if reason != "" {
		out = append(out, DockingReason.String(reason))
	}
	return out
}
