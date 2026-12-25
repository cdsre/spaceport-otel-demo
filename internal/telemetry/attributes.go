package telemetry

import (
	"fmt"

	"spaceport/internal/domain"

	"go.opentelemetry.io/otel/attribute"
)

// Attribute keys that are not part of the OpenTelemetry semantic conventions.
const (
	VoyageID         = attribute.Key("spaceport.voyage.id")
	AttemptNumber    = attribute.Key("spaceport.attempt.number")
	ClearanceID      = attribute.Key("spaceport.clearance.id")
	Decision         = attribute.Key("spaceport.clearance.decision")
	DenialReason     = attribute.Key("spaceport.clearance.denial.reason")
	DenialReasons    = attribute.Key("spaceport.clearance.denial.reasons")
	Retryable        = attribute.Key("spaceport.clearance.retryable")
	TTL              = attribute.Key("spaceport.clearance.ttl_s")
	Remaining        = attribute.Key("spaceport.clearance.remaining_s")
	LandingResult    = attribute.Key("spaceport.landing.result")
	DepartureResult  = attribute.Key("spaceport.departure.result")
	BayRequested     = attribute.Key("spaceport.bay.requested_id")
	BaysFree         = attribute.Key("spaceport.station.bays.free")
	PassengersLeft   = attribute.Key("spaceport.station.passengers.available")
	CargoLeft        = attribute.Key("spaceport.station.cargo.available_t")
	Outcome          = attribute.Key("spaceport.outcome")
	OutcomeMessage   = attribute.Key("spaceport.outcome.message")
	DockDuration     = attribute.Key("spaceport.dock.duration_s")
	ApproachDuration = attribute.Key("spaceport.approach.duration_s")
	Corrections      = attribute.Key("spaceport.approach.course_corrections")
	DockedDuration   = attribute.Key("spaceport.docked.duration_s")

	Mayday           = attribute.Key("spaceport.mayday")
	AllianceOverride = attribute.Key("spaceport.clearance.alliance_override")
	BumpedClearance  = attribute.Key("spaceport.clearance.bumped.clearance_id")
	BumpedShip       = attribute.Key("spaceport.clearance.bumped.ship_id")
	BumpedByShip     = attribute.Key("spaceport.clearance.bumped_by.ship_id")
	Replayed         = attribute.Key("spaceport.request.replayed")
	Weather          = attribute.Key("spaceport.weather")
	Resends          = attribute.Key("spaceport.comms.resends")

	Occupants       = attribute.Key("spaceport.station.occupants")
	LongestStayShip = attribute.Key("spaceport.station.longest_stay.ship_id")
	LongestStay     = attribute.Key("spaceport.station.longest_stay.duration_s")

	ClampDuration   = attribute.Key("spaceport.bay.clamp.duration_s")
	MeasuredMass    = attribute.Key("spaceport.bay.measured_mass_t")
	MassDiscrepancy = attribute.Key("spaceport.bay.mass_discrepancy_t")

	HeldUpBy          = attribute.Key("spaceport.turnaround.held_up_by")
	TurnaroundTime    = attribute.Key("spaceport.turnaround.duration_s")
	RefuelTime        = attribute.Key("spaceport.turnaround.refuelling.duration_s")
	CustomsTime       = attribute.Key("spaceport.turnaround.customs.duration_s")
	CustomsResult     = attribute.Key("spaceport.customs.result")
	CustomsQueueTime  = attribute.Key("spaceport.customs.queue.duration_s")
	CustomsQueueAhead = attribute.Key("spaceport.customs.queue.ahead")
	InspectionTime    = attribute.Key("spaceport.customs.inspection.duration_s")
)

func Ship(s domain.Ship) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("spaceport.ship.id", s.ID),
		attribute.String("spaceport.ship.name", s.Name),
		attribute.String("spaceport.ship.class", s.Class),
		attribute.String("spaceport.ship.alliance", s.Alliance),
		attribute.Float64("spaceport.ship.length_m", s.LengthM),
		attribute.Float64("spaceport.ship.dry_mass_t", s.DryMassT),
		attribute.String("spaceport.ship.collar", s.Collar),
		attribute.Int("spaceport.ship.crew", s.Crew),
		attribute.String("spaceport.ship.nav_firmware", s.NavFirmware),
	}
}

func Manifest(s domain.Ship, m domain.Manifest) []attribute.KeyValue {
	return []attribute.KeyValue{
		VoyageID.String(m.VoyageID),
		attribute.String("spaceport.manifest.cargo.type", m.CargoType),
		attribute.Float64("spaceport.manifest.cargo.mass_t", m.CargoMassT),
		attribute.Int("spaceport.manifest.hazard_class", m.HazardClass),
		attribute.Int("spaceport.manifest.passengers", m.Passengers),
		attribute.Float64("spaceport.manifest.gross_mass_t", domain.GrossMassT(s, m)),
	}
}

func Station(s domain.Station) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("spaceport.station.id", s.ID),
		attribute.String("spaceport.station.name", s.Name),
		attribute.String("spaceport.station.kind", s.Kind),
		attribute.String("spaceport.station.alliance", s.Alliance),
		attribute.Int("spaceport.station.bays.total", len(s.Bays)),
		attribute.Int("spaceport.station.passengers.capacity", s.PassengerCapacity),
		attribute.Float64("spaceport.station.cargo.capacity_t", s.CargoCapacityT),
	}
}

func Bay(b domain.Bay) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("spaceport.bay.id", b.ID),
		attribute.Float64("spaceport.bay.max_length_m", b.MaxLengthM),
		attribute.Float64("spaceport.bay.max_mass_t", b.MaxMassT),
		attribute.StringSlice("spaceport.bay.collars", b.Collars),
		attribute.Int("spaceport.bay.hazmat_rating", b.HazmatRating),
	}
}

func Checks(checks []domain.Check) []attribute.KeyValue {
	var out []attribute.KeyValue
	for _, c := range checks {
		p := "spaceport.check." + c.Name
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
