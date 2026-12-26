package control

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCheckInRejectsErrorReplies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	if _, err := NewLink(srv.URL, Status{ID: "tidewalker"}, nil).checkIn(t.Context()); err == nil {
		t.Error("an error reply must not count as fresh directives")
	}
}

func TestLinkFollowsTrafficControlAndSurvivesItsLoss(t *testing.T) {
	s := newServer(t)
	command(t, s, "weather", Storm)
	srv := httptest.NewServer(s.Internal())
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l := NewLink(srv.URL, Status{ID: "tidewalker", Role: "ship"}, nil)
	go l.Run(ctx)

	until := func(what string, ok func() bool) {
		t.Helper()
		for range 500 {
			if ok() {
				return
			}
			l.Update(func(st *Status) { st.Phase = "docked" }) // an update sends a check-in at once
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("never happened: %s", what)
	}
	until("the storm arrives", func() bool { return l.Directives().Weather == Storm })
	until("the new phase is reported", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.statuses["tidewalker"].Phase == "docked"
	})
	srv.Close()
	until("conditions return to normal", func() bool { return l.Directives() == Directives{} })
}

func TestNilLinkDoesNothing(t *testing.T) {
	var l *Link
	l.Update(func(*Status) { t.Error("called") })
	l.SetFlight(Flight{})
	if l.Directives() != (Directives{}) {
		t.Error("a nil link has no directives")
	}
}
