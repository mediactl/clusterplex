package search

import (
	"github.com/prometheus/client_golang/prometheus"

	plexplatform "github.com/mediactl/clusterplex/pkg/plex/platform"
)

// Metrics counts the searches of the library the proxy saw.
type Metrics struct {
	requests *prometheus.CounterVec
	added    prometheus.Counter
}

// NewMetrics builds the counters and registers them with reg (nil registers
// nothing).
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_search_requests_total",
			Help: "Searches of the library the proxy saw, by the client's platform, the route asked (library is /library/search, hubs is /hubs/search) and what became of the search",
		}, []string{"platform", "route", "result"}),
		added: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "clusterplex_search_titles_added_total",
			Help: "Titles of Plex's cloud catalogue added to the library's search answers",
		}),
	}
	if reg != nil {
		reg.MustRegister(m.requests, m.added)
	}
	return m
}

func (m *Metrics) count(who caller, result string, added int) {
	if m == nil {
		return
	}
	m.requests.WithLabelValues(plexplatform.Label(who.platform), who.route, result).Inc()
	if added > 0 {
		m.added.Add(float64(added))
	}
}
