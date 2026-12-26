package domain

// Docking statuses say what happened to a ship.
const (
	DockingCleared = "cleared"
	DockingLanded  = "landed"
	DockingDenied  = "denied"
	DockingExpired = "expired"
	DockingBumped  = "bumped"
	DockingRefused = "refused"
	DockingFailed  = "failed"
)

// FaultyFirmware flies badly with Cryogenics aboard, and FixedFirmware does not.
const (
	FaultyFirmware = "4.2.0"
	FixedFirmware  = "4.2.1"
	Cryogenics     = "cryogenics"
)
