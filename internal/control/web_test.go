package control

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMapIsServedWithAStrictPolicy(t *testing.T) {
	h := newServer(t).Public()
	for path, kind := range map[string]string{"/": "text/html", "/map.css": "text/css", "/map.js": "text/javascript"} {
		w := call(h, "GET", path, "")
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), kind) || w.Body.Len() == 0 {
			t.Errorf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	if policy := call(h, "GET", "/", "").Header().Get("Content-Security-Policy"); policy == "" || strings.Contains(policy, "unsafe") {
		t.Errorf("policy: %q", policy)
	}
}

// stalledWriter is a client that stops reading: writes to it block until release is closed.
type stalledWriter struct {
	*httptest.ResponseRecorder
	writing chan struct{}
	release chan struct{}
}

func (w stalledWriter) Write(p []byte) (int, error) {
	close(w.writing)
	<-w.release
	return len(p), nil
}

func TestStalledClientDoesNotBlockCheckIns(t *testing.T) {
	for _, req := range []struct{ method, path, body string }{
		{"GET", "/api/state", ""}, {"POST", "/api/flights", goodOrder}, {"GET", "/api/flights/known", ""}, {"GET", "/api/flights/unknown", ""},
	} {
		s := newServer(t)
		s.flights["known"] = Flight{OrderID: "known", State: "flying"}
		w := stalledWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
		go s.Public().ServeHTTP(w, httptest.NewRequest(req.method, req.path, strings.NewReader(req.body)))
		<-w.writing
		done := make(chan struct{})
		go func() { s.accept(ship("tidewalker")); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Errorf("%s %s holds up check-ins", req.method, req.path)
		}
		close(w.release)
	}
}
