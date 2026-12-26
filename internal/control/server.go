package control

import (
	"crypto/rand"
	"embed"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"spaceport/internal/api"
	"spaceport/internal/domain"
)

//go:embed web
var web embed.FS

const (
	maxQueue    = 10
	silentAfter = 5 * time.Second
	maxFlights  = 500
)

type seen struct {
	Status
	at time.Time
}

type Server struct {
	universe  *domain.Universe
	aspireURL string
	now       func() time.Time

	mu       sync.Mutex
	statuses map[string]seen
	weather  string
	firmware map[string]string // ship id to version
	active   map[string]string // incident to target
	queue    []domain.Order
	assigned map[string]domain.Order // charter ship id to its order
	flights  map[string]Flight
	order    []string // flight ids, oldest first
}

func NewServer(u *domain.Universe, aspireURL string) *Server {
	return &Server{universe: u, aspireURL: strings.TrimRight(aspireURL, "/"), now: time.Now, weather: Clear,
		statuses: map[string]seen{}, firmware: map[string]string{}, active: map[string]string{},
		assigned: map[string]domain.Order{}, flights: map[string]Flight{}}
}

// Public serves the map. It never exposes incidents or directives.
func (s *Server) Public() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src data:; frame-ancestors 'none'")
		http.ServeFileFS(w, r, web, "web/map.html")
	})
	for _, name := range []string{"map.css", "map.js"} {
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, web, "web/"+name) })
	}
	mux.HandleFunc("GET /api/options", s.options)
	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("POST /api/flights", s.bookFlight)
	mux.HandleFunc("GET /api/flights/{id}", s.getFlight)
	return mux
}

// Internal serves check-ins and demo controls. Its port must not be published.
func (s *Server) Internal() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /checkin", s.checkIn)
	mux.HandleFunc("POST /control/{topic}/{action}", func(w http.ResponseWriter, r *http.Request) {
		msg, err := s.command(r.PathValue("topic"), r.PathValue("action"))
		if err != nil {
			api.WriteError(w, http.StatusBadRequest, "invalid_command", err.Error())
			return
		}
		api.Write(w, http.StatusOK, map[string]string{"message": msg})
	})
	return mux
}

func (s *Server) command(topic, action string) (string, error) {
	switch topic + " " + action {
	case "weather storm", "weather clear":
		s.mu.Lock()
		defer s.mu.Unlock()
		s.weather = action
		return map[string]string{Storm: "A solar storm is scrambling ship communications.", Clear: "Skies are clear."}[action], nil
	case "rollout canary", "rollout all", "rollout undo":
		return s.rollout(action), nil
	case "incident reveal":
		return s.reveal(), nil
	case "incident clear":
		s.mu.Lock()
		defer s.mu.Unlock()
		clear(s.active)
		return "All incidents cleared.", nil
	}
	if topic == "incident" {
		return s.startIncident(action)
	}
	return "", errors.New("unknown command")
}

// rollout upgrades affected ships from their next voyage. The canary leaves the last one behind to compare.
func (s *Server) rollout(action string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.firmware)
	if action == "undo" {
		return "Every ship is back on its original firmware."
	}
	var affected, names []string
	for _, sh := range s.universe.Ships {
		if sh.Autonomous() && sh.NavFirmware == domain.FaultyFirmware {
			affected, names = append(affected, sh.ID), append(names, sh.Name)
		}
	}
	held := ""
	if action == "canary" && len(affected) > 1 {
		held = "\n" + names[len(names)-1] + " stays on " + domain.FaultyFirmware + " for comparison."
		affected, names = affected[:len(affected)-1], names[:len(names)-1]
	}
	for _, id := range affected {
		s.firmware[id] = domain.FixedFirmware
	}
	return strings.Join(names, " and ") + " will load firmware " + domain.FixedFirmware + " before their next voyage." + held
}

func (s *Server) checkIn(w http.ResponseWriter, r *http.Request) {
	var in CheckIn
	if err := api.Read(w, r, &in); err != nil || in.Status.ID == "" {
		api.WriteError(w, http.StatusBadRequest, api.CodeInvalidRequest, "")
		return
	}
	api.Write(w, http.StatusOK, s.accept(in))
}

func (s *Server) accept(in CheckIn) Directives {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := in.Status.ID
	s.statuses[id] = seen{in.Status, s.now()}
	d := Directives{Weather: s.weather, Firmware: s.firmware[id]}
	for name, target := range s.active {
		incidents[name].apply(target, id, &d)
	}
	if sh, ok := s.universe.Ship(id); ok && sh.Charter {
		d.Order = s.dispatch(id, in)
	}
	return d
}

// dispatch records a charter's progress and hands it the next order. An order is repeated until it is done.
func (s *Server) dispatch(id string, in CheckIn) *domain.Order {
	o, busy := s.assigned[id]
	if busy && in.Flight != nil && in.Flight.OrderID == o.ID {
		s.flights[o.ID] = *in.Flight
		if in.Flight.State == "done" {
			delete(s.assigned, id)
			busy = false
		}
	}
	if !busy && in.Status.Phase == "idle" && len(s.queue) > 0 {
		o, busy = s.queue[0], true
		s.queue = s.queue[1:]
		s.assigned[id] = o
		s.flights[o.ID] = Flight{OrderID: o.ID, State: "flying"}
	}
	if !busy {
		return nil
	}
	return &o
}

func (s *Server) bookFlight(w http.ResponseWriter, r *http.Request) {
	var o domain.Order
	if err := api.Read(w, r, &o); err != nil {
		api.WriteError(w, http.StatusBadRequest, api.CodeInvalidRequest, "The order could not be read.")
		return
	}
	o.Callsign = strings.TrimSpace(o.Callsign)
	if err := s.universe.ValidateOrder(o); err != nil {
		api.WriteError(w, http.StatusBadRequest, "invalid_order", err.Error())
		return
	}
	f, ok := s.enqueue(o)
	if !ok {
		api.WriteError(w, http.StatusServiceUnavailable, "charters_busy", "All charter ships are busy and the queue is full. Try again shortly.")
		return
	}
	api.Write(w, http.StatusAccepted, f)
}

// enqueue books an order, or reports false when the queue is full.
func (s *Server) enqueue(o domain.Order) (Flight, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) >= maxQueue {
		return Flight{}, false
	}
	o.ID = "flt-" + rand.Text()[:12]
	s.queue = append(s.queue, o)
	s.flights[o.ID] = Flight{OrderID: o.ID, State: "queued"}
	s.order = append(s.order, o.ID)
	if len(s.order) > maxFlights {
		delete(s.flights, s.order[0])
		s.order = s.order[1:]
	}
	return s.flight(o.ID)
}

// flight looks up a flight and its place in the queue. The caller holds the lock.
func (s *Server) flight(id string) (Flight, bool) {
	f, ok := s.flights[id]
	if f.State == "queued" {
		f.Ahead = slices.IndexFunc(s.queue, func(o domain.Order) bool { return o.ID == id })
	}
	return f, ok
}

func (s *Server) getFlight(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	f, ok := s.flight(r.PathValue("id"))
	s.mu.Unlock()
	if !ok {
		api.WriteError(w, http.StatusNotFound, "unknown_flight", "")
		return
	}
	api.Write(w, http.StatusOK, f)
}

// state writes only after snapshot returns, so a slow client cannot hold the lock.
func (s *Server) state(w http.ResponseWriter, _ *http.Request) {
	api.Write(w, http.StatusOK, s.snapshot())
}

func (s *Server) snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	ships, stations := []Status{}, []Status{}
	for id, st := range s.statuses {
		switch {
		case now.Sub(st.at) > silentAfter:
			if st.Role == "ship" {
				delete(s.statuses, id)
			}
		case st.Role == "ship":
			ships = append(ships, st.Status)
		case st.Role == "station":
			stations = append(stations, st.Status)
		}
	}
	byID := func(a, b Status) int { return strings.Compare(a.ID, b.ID) }
	slices.SortFunc(ships, byID)
	slices.SortFunc(stations, byID)
	return map[string]any{"now": now, "weather": s.weather, "ships": ships, "stations": stations}
}

func (s *Server) options(w http.ResponseWriter, _ *http.Request) {
	type station struct {
		ID           string  `json:"id"`
		Name         string  `json:"name"`
		Kind         string  `json:"kind"`
		Alliance     string  `json:"alliance"`
		X            float64 `json:"x"`
		Y            float64 `json:"y"`
		ScenarioOnly bool    `json:"scenario_only"`
	}
	type alliance struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	var stations []station
	for _, st := range s.universe.Stations {
		stations = append(stations, station{st.ID, st.Name, st.Kind, st.Alliance, st.X, st.Y, st.ScenarioOnly})
	}
	alliances := []alliance{{domain.Neutral, "Neutral"}}
	for _, a := range s.universe.Alliances {
		alliances = append(alliances, alliance(a))
	}
	api.Write(w, http.StatusOK, map[string]any{"stations": stations, "alliances": alliances, "hulls": domain.Hulls,
		"cargoes": domain.Cargoes, "firmwares": domain.Firmwares, "trace_url": s.aspireURL + "/traces/detail/"})
}
