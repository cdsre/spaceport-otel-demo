package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"spaceport/internal/domain"
)

func newServer(t *testing.T) *Server {
	t.Helper()
	u, err := domain.LoadUniverse("../../config/universe.yaml", 1)
	if err != nil {
		t.Fatal(err)
	}
	return NewServer(u, "http://aspire/")
}

func call(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func command(t *testing.T, s *Server, topic, action string) string {
	t.Helper()
	msg, err := s.command(topic, action)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func ship(id string) CheckIn { return CheckIn{Status: Status{ID: id, Role: "ship", Phase: "transit"}} }

func TestPublicSideRevealsNoIncidentsAndTakesNoCommands(t *testing.T) {
	s := newServer(t)
	for _, n := range incidentNames() {
		command(t, s, "incident", n)
	}
	command(t, s, "rollout", "canary")
	s.accept(ship("tidewalker"))
	if d := s.accept(CheckIn{Status: Status{ID: CustomsID, Role: "customs"}}); d.SlowInspector == "" || d.LaxInspector == "" {
		t.Errorf("customs was not told: %+v", d)
	}
	body := call(s.Public(), "GET", "/api/state", "").Body.String() + call(s.Public(), "GET", "/api/options", "").Body.String()
	for _, secret := range []string{"hidden_cargo", "loiter", "slow_", "incident", "target", "lax_", "echo", "registry", "pump", "customs"} {
		if strings.Contains(body, secret) {
			t.Errorf("public API mentions %q", secret)
		}
	}
	for _, path := range []string{"/checkin", "/control/incident/reveal"} {
		if code := call(s.Public(), "POST", path, "{}").Code; code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
			t.Errorf("%s on the public side: %d", path, code)
		}
	}
}

func TestRandomIncidentGivesOnlyTheComplaint(t *testing.T) {
	s := newServer(t)
	for range 20 {
		msg := command(t, s, "incident", "random")
		if len(s.active) != 1 {
			t.Fatalf("%d incidents active", len(s.active))
		}
		for name, in := range incidents {
			if strings.Contains(msg, in.title) {
				t.Fatalf("names the incident: %s", msg)
			}
			if _, active := s.active[name]; strings.Contains(msg, in.briefing) != active {
				t.Fatalf("incident %s: wrong complaint: %s", name, msg)
			}
		}
	}
	command(t, s, "incident", "clear")
	if d := s.accept(ship("tidewalker")); d.LoiterAt != "" || d.HiddenCargo {
		t.Error("clear left something running")
	}
}

func TestRollout(t *testing.T) {
	s := newServer(t)
	upgraded := func() (ids []string) {
		for _, sh := range s.universe.Ships {
			if s.accept(ship(sh.ID)).Firmware == domain.FixedFirmware {
				ids = append(ids, sh.ID)
			}
		}
		return ids
	}
	command(t, s, "rollout", "canary")
	if got := upgraded(); !slices.Equal(got, []string{"copper-heron", "ember-crown"}) {
		t.Errorf("canary: %v", got)
	}
	command(t, s, "rollout", "all")
	if got := upgraded(); len(got) != 3 {
		t.Errorf("all: %v", got)
	}
	command(t, s, "rollout", "undo")
	if got := upgraded(); len(got) != 0 {
		t.Errorf("undo: %v", got)
	}
}

// Each incident must be explained by its cause alone, not by something that happens to match it.
func TestIncidentsAreNotConfounded(t *testing.T) {
	s := newServer(t)
	fleet := map[string]domain.Ship{}
	for _, sh := range s.universe.Ships {
		if sh.Autonomous() {
			fleet[sh.ID] = sh
		}
	}
	for _, name := range []string{"1", "3", "5"} {
		for _, target := range incidents[name].targets {
			if _, ok := fleet[target]; !ok {
				t.Errorf("incident %s targets %q, which does not fly", name, target)
			}
		}
	}
	for _, target := range append(slices.Clone(incidents["1"].targets), incidents["5"].targets...) {
		if !slices.ContainsFunc(s.universe.Ships, func(o domain.Ship) bool {
			return o.Autonomous() && o.ID != target && o.Class == fleet[target].Class && o.NavFirmware != fleet[target].NavFirmware
		}) {
			t.Errorf("%s: class or firmware would explain it", target)
		}
	}

	for _, target := range append(slices.Clone(incidents["6"].targets), incidents["8"].targets...) {
		if st, ok := s.universe.Station(target); !ok || st.ScenarioOnly {
			t.Errorf("%q is not a station the fleet visits", target)
		}
	}
	for _, target := range incidents["7"].targets {
		if n := len(slices.DeleteFunc(slices.Clone(s.universe.Ships), func(o domain.Ship) bool { return !o.Autonomous() || o.Alliance != target })); n < 2 {
			t.Errorf("only %d ships fly for %q, so ship and alliance cannot be told apart", n, target)
		}
	}
	hazardous := 0
	for _, c := range domain.Cargoes {
		if c.Hazard >= 1 {
			hazardous++
		}
	}
	if hazardous < 2 || hazardous == len(domain.Cargoes) {
		t.Error("hazard class must explain the empty tanks better than cargo type")
	}

	st, _ := s.universe.Station(SlowBayStation)
	light, heavy, both := 0, 0, 0
	for _, sh := range fleet {
		lo, hi := domain.Manifest{CargoMassT: 0.2 * sh.CargoCapacityT}, domain.Manifest{CargoMassT: sh.CargoCapacityT, Passengers: sh.PassengerCapacity}
		all := domain.Availability{FreeBays: st.Bays, PassengersLeft: st.PassengerCapacity, CargoLeftT: st.CargoCapacityT}
		if a := domain.Assess(sh, lo, st, all); a.Bay == nil || a.Bay.ID != SlowBay || !domain.CheckAlliance(sh, st).Passed {
			continue
		}
		lightest, heaviest := domain.GrossMassT(sh, lo), domain.GrossMassT(sh, hi)
		switch {
		case heaviest*1.01 < SlowBayAboveT:
			light++
		case lightest > SlowBayAboveT:
			heavy++
		default:
			both++
		}
	}
	if light == 0 || heavy == 0 || both == 0 {
		t.Errorf("bay %s sees light=%d heavy=%d both=%d; mass and ship cannot be told apart", SlowBay, light, heavy, both)
	}

	kestrel, _ := s.universe.Station(LoiterStation)
	for _, target := range incidents["3"].targets {
		free := domain.Availability{FreeBays: kestrel.Bays, PassengersLeft: 1000, CargoLeftT: 10000}
		held := domain.Assess(fleet[target], domain.Manifest{}, kestrel, free).Bay
		free.FreeBays = slices.DeleteFunc(slices.Clone(kestrel.Bays), func(b domain.Bay) bool { return b.ID == held.ID })
		victims := 0
		for id, sh := range fleet {
			if id != target && slices.Contains(domain.Assess(sh, domain.Manifest{}, kestrel, free).Reasons, domain.ReasonStationFull) {
				victims++
			}
		}
		if victims < 2 {
			t.Errorf("%s would only hold up %d ships", target, victims)
		}
	}
}

const goodOrder = `{"callsign":"Ada's Ark","class":"courier","alliance":"neutral","firmware":"4.1.3","station_id":"kestrel","cargo_type":"ore","cargo_mass_t":10,"passengers":2}`

func TestCharterOrderLifecycle(t *testing.T) {
	s := newServer(t)
	get := func(id string) (f Flight) {
		_ = json.Unmarshal(call(s.Public(), "GET", "/api/flights/"+id, "").Body.Bytes(), &f)
		return f
	}
	book := func() (f Flight) {
		w := call(s.Public(), "POST", "/api/flights", goodOrder)
		if w.Code != http.StatusAccepted {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		_ = json.Unmarshal(w.Body.Bytes(), &f)
		return f
	}
	first, second := book(), book()
	if second.State != "queued" || second.Ahead != 1 {
		t.Fatalf("%+v", second)
	}
	idle := CheckIn{Status: Status{ID: "charter-1", Role: "ship", Phase: "idle"}}
	if d := s.accept(idle); d.Order == nil || d.Order.ID != first.OrderID {
		t.Fatalf("%+v", d)
	}
	if d := s.accept(idle); d.Order == nil || d.Order.ID != first.OrderID {
		t.Fatal("an unfinished order must be repeated")
	}
	busy := CheckIn{Status: Status{ID: "charter-1", Role: "ship", Phase: "docked"}, Flight: &Flight{OrderID: first.OrderID, State: "done", Outcome: "landed", TraceID: "abc"}}
	if d := s.accept(busy); d.Order != nil {
		t.Fatal("a docked charter must not get another order")
	}
	if f := get(first.OrderID); f.Outcome != "landed" || f.TraceID != "abc" {
		t.Fatalf("%+v", f)
	}
	if d := s.accept(idle); d.Order == nil || d.Order.ID != second.OrderID {
		t.Fatal("the next order should follow")
	}
	if d := s.accept(ship("tidewalker")); d.Order != nil {
		t.Fatal("only charters take orders")
	}
	for range maxQueue {
		book()
	}
	if w := call(s.Public(), "POST", "/api/flights", goodOrder); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a full queue should say so: %d", w.Code)
	}
}

func TestBadOrdersAreRejected(t *testing.T) {
	s := newServer(t)
	for _, change := range [][2]string{
		{"Ada's Ark", "<script>"}, {"Ada's Ark", ""}, {"Ada's Ark", strings.Repeat("a", 25)},
		{"kestrel", "pinhole"}, {"neutral", "pirates"}, {"4.1.3", "9.9.9"}, {`"ore"`, `"gold"`},
		{`_t":10`, `_t":41`}, {`_t":10`, `_t":-1`}, {`passengers":2`, `passengers":11`}, {"courier", "yacht"},
	} {
		if w := call(s.Public(), "POST", "/api/flights", strings.Replace(goodOrder, change[0], change[1], 1)); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", change, w.Code)
		}
	}
}
