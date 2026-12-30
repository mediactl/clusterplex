package plexposters

import (
	"strconv"

	"github.com/prometheus/client_golang/prometheus"

	plexplatform "github.com/mediactl/clusterplex/pkg/plex/platform"
)

// Metrics counts the poster requests the proxy saw.
type Metrics struct {
	requests *prometheus.CounterVec
	answers  *prometheus.CounterVec
}

// NewMetrics builds the counter and registers it with reg (nil registers
// nothing).
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{requests: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "clusterplex_poster_requests_total",
		Help: "Requests to Plex's photo transcoder the proxy saw, by the client's platform, the width asked for (the bucket's upper bound, in pixels) and what the request would have met",
	}, []string{"platform", "width", "request"})}
	m.answers = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "clusterplex_poster_answers_total",
		Help: "Requests to Plex's photo transcoder by what the proxy did with them in serve mode: served is a compact poster answered here, any other result is why the request was left to Plex",
	}, []string{"result"})
	if reg != nil {
		reg.MustRegister(m.requests, m.answers)
	}
	return m
}

func (m *Metrics) answered(result string) {
	if m == nil {
		return
	}
	m.answers.WithLabelValues(result).Inc()
}

func (m *Metrics) count(r Request, request string) {
	if m == nil {
		return
	}
	m.requests.WithLabelValues(plexplatform.Label(r.Platform), widthLabel(r.Width), request).Inc()
}

// widthBuckets are the upper bounds, in pixels asked for, a request's width
// is counted under.
var widthBuckets = []int{100, 150, 200, 250, 300, 400, 450, 500, 600, 800, 1000}

func widthLabel(w int) string {
	if w <= 0 {
		return "none"
	}
	for _, b := range widthBuckets {
		if w <= b {
			return strconv.Itoa(b)
		}
	}
	return "+Inf"
}
