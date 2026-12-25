package ship

import (
	"errors"
	"io"
	"math/rand/v2"
	"net/http"

	"spaceport/internal/domain"
)

var errNoReply = errors.New("no reply received")

// Radio carries messages, delaying and losing some of them while a storm is active.
type Radio struct {
	Base    http.RoundTripper
	Storm   func() bool
	Timings domain.Timings
	Chance  func() float64 // 0 to 1, random when nil
}

func (r *Radio) RoundTrip(req *http.Request) (*http.Response, error) {
	if !r.Storm() {
		return r.Base.RoundTrip(req)
	}
	chance := rand.Float64
	if r.Chance != nil {
		chance = r.Chance
	}
	silence := func(err error) (*http.Response, error) {
		if waitErr := Sleep(req.Context(), r.Timings.StormSilence); waitErr != nil {
			return nil, waitErr
		}
		return nil, err
	}
	if err := Sleep(req.Context(), r.Timings.StormDelay.Pick()); err != nil {
		return nil, err
	}
	switch c := chance(); {
	case c < 0.15: // the request is lost
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return silence(errNoReply)
	case c < 0.30: // the request arrives but the reply is lost
		resp, err := r.Base.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return silence(errNoReply)
	}
	return r.Base.RoundTrip(req)
}
