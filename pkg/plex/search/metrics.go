package search

import (
	"github.com/prometheus/client_golang/prometheus"

	plexplatform "github.com/mediactl/clusterplex/pkg/plex/platform"
)

// Metrics counts the searches of the library the proxy saw.
type Metrics struct {
	requests *prometheus.CounterVec
	added    prometheus.Counter
	withheld *prometheus.CounterVec
	guided   prometheus.Counter
	titles   *prometheus.CounterVec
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
		withheld: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_search_titles_withheld_total",
			Help: "Titles of Plex's cloud catalogue the library lacks that were not added because the account's share does not show them, by reason (rating: a content rating the share does not allow; unrated: the share allows only some ratings and the title has none; unread: the title's rating was not given, the cloud keeping its page for an account or not answering; label: the share shows only what carries a label)",
		}, []string{"reason"}),
		guided: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "clusterplex_search_guide_rows_added_total",
			Help: "Rows of the server's Live TV guide added to the library's search answers",
		}),
	}
	m.titles = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "clusterplex_search_title_requests_total",
		Help: "Requests that named a title of Plex's cloud catalogue by its id, as an app makes of a row a search added, by the client's platform, what was asked (page: the title's page; children: what it holds; other: anything else) and what became of it (served: answered from the cloud's; observed, not_taken, withheld, unknown, cloud_failed, not_json: left to Plex)",
	}, []string{"platform", "asked", "result"})
	if reg != nil {
		reg.MustRegister(m.requests, m.added, m.withheld, m.guided, m.titles)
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

func (m *Metrics) withhold(reason string) {
	if m == nil {
		return
	}
	m.withheld.WithLabelValues(reason).Inc()
}

func (m *Metrics) guide(rows int) {
	if m == nil {
		return
	}
	m.guided.Add(float64(rows))
}

func (m *Metrics) title(who caller, result string) {
	if m == nil {
		return
	}
	m.titles.WithLabelValues(plexplatform.Label(who.platform), who.route, result).Inc()
}
