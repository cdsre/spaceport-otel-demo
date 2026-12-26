package main

import (
	"strings"
	"testing"
)

func TestUnknownCommandsShowUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}, {"control", "weather"}} {
		if err := run(t.Context(), args); err == nil || !strings.Contains(err.Error(), usage) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestBadShipsAndStationsAreNamed(t *testing.T) {
	t.Setenv("SPACEPORT_UNIVERSE", "../../config/universe.yaml")
	for _, role := range []string{"ship", "station"} {
		if err := run(t.Context(), []string{role, "-id", "nowhere"}); err == nil || !strings.Contains(err.Error(), `"nowhere"`) {
			t.Errorf("%s: %v", role, err)
		}
	}
}
