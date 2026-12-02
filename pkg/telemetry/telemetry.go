// Package telemetry holds the manager's tracer and Prometheus series.
package telemetry

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"

	"github.com/mediactl/clusterplex/pkg/plex/activity"
)

// Metrics are the manager's Prometheus series.
type Metrics struct {
	// ActiveJobs counts helper processes running on this node.
	ActiveJobs prometheus.Gauge
	// JobsRouted counts intercepted jobs by binary and where they ran.
	JobsRouted *prometheus.CounterVec
	// VideoRefusals counts the video conversions refused, by reason: no-pool,
	// full, shape, worker-error or cancelled (pkg/video.Reason).
	VideoRefusals *prometheus.CounterVec
	// VideoConversions counts the conversions by the pool that took them
	// (gpu, cpu); VideoPassedOver each pool passed over for one, by pool
	// and reason (full, ineligible).
	VideoConversions *prometheus.CounterVec
	VideoPassedOver  *prometheus.CounterVec
	// VideoStartup is each conversion's start-up overhead: its first
	// segment's arrival less the input time that segment covers (the
	// owner's target: about 2 s at most).
	VideoStartup prometheus.Histogram
	// LeaderStatus is 1 on the pod that holds the plex.tv lease.
	LeaderStatus prometheus.Gauge
	// ProxyConnections counts open client connections through the port proxy.
	ProxyConnections prometheus.Gauge
	// PlexServing is 1 while this pod's Plex is answering for its library.
	PlexServing prometheus.Gauge
	// PlexSessions counts the items this pod's Plex is playing to clients.
	PlexSessions prometheus.Gauge
	// PlexTranscodeSessions counts those it is transcoding.
	PlexTranscodeSessions prometheus.Gauge
	// ProvisionRuns counts provisioner passes by result.
	ProvisionRuns *prometheus.CounterVec
	// LibraryAgentDrift is 1 while a configured library is on another agent.
	LibraryAgentDrift *prometheus.GaugeVec
	// ClustarrScans counts rescans sent for clustarr changes, by scope.
	ClustarrScans *prometheus.CounterVec
	// ClustarrRefreshes counts item refreshes sent for clustarr changes.
	ClustarrRefreshes prometheus.Counter
	// ClustarrUnmappable counts clustarr paths no pathMapping covers.
	ClustarrUnmappable prometheus.Counter
	// ClustarrUncovered counts mapped paths no library covers.
	ClustarrUncovered prometheus.Counter
	// ClustarrWatchSynced is 1 once the clustarr watch has synced, 0 while
	// it has not within its timeout.
	ClustarrWatchSynced prometheus.Gauge
	// SeedFiles counts the seeder's outcomes per file (pkg/plexseed): seeded,
	// unmatched (Plex has no part for it) or error.
	SeedFiles *prometheus.CounterVec
	// ProjectionMissingFiles counts what the projection's sweeps did with
	// files that are gone (pkg/plexproject.Sweep), by action: removed,
	// revived, or projected (clustarr names a file that is not there).
	ProjectionMissingFiles *prometheus.CounterVec
	// ItemsTold counts the items a pusher told the items route
	// (pkg/plexextras), by outcome: stored (new or changed), unchanged
	// (already held as told) or deleted.
	ItemsTold *prometheus.CounterVec
	// ItemExtrasApplied counts the rows of Plex the pushed extras were
	// written onto, by what asked: told (a push), refresh (Plex finished
	// refreshing the item, which erases them) or pass (the watcher's
	// backstop, which should find little once the other two work).
	ItemExtrasApplied *prometheus.CounterVec
	// LiveTVStaleGrabsEnded counts the Live TV grabs this pod ended because
	// no player watched them (pkg/plex/livetv.StaleGrabs).
	LiveTVStaleGrabsEnded prometheus.Counter
	// Activity is what Tautulli would report about this pod's Plex: its
	// streams, plays, watch time, library and version (pkg/plex/activity).
	Activity *activity.Monitor
}

// InitTelemetry returns the tracer and registers the metrics.
func InitTelemetry() (trace.Tracer, *Metrics) {
	tracer := otel.Tracer("clusterplex")

	metrics := &Metrics{
		ActiveJobs: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "clusterplex_active_jobs",
			Help: "Plex helper processes currently running on this node",
		}),
		JobsRouted: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_jobs_routed_total",
			Help: "Intercepted Plex helper invocations by binary and execution mode (local or remote)",
		}, []string{"binary", "mode"}),
		VideoRefusals: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_video_refusals_total",
			Help: "Video conversions refused rather than run on the GPU pool, by reason (no-pool, full, shape, worker-error, cancelled)",
		}, []string{"reason"}),
		VideoConversions: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_video_conversions_total",
			Help: "Video conversions started, by the pool that took them (gpu, cpu)",
		}, []string{"pool"}),
		VideoPassedOver: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_video_pool_passed_over_total",
			Help: "A pool passed over for a conversion, by pool and reason (full, ineligible)",
		}, []string{"pool", "reason"}),
		VideoStartup: promauto.NewHistogram(prometheus.HistogramOpts{
			Name:    "clusterplex_video_startup_overhead_seconds",
			Help:    "A video conversion's first segment's arrival less the input time it covers",
			Buckets: []float64{0.25, 0.5, 1, 1.5, 2, 3, 5, 10, 20},
		}),
		LeaderStatus: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "clusterplex_manager_is_leader",
			Help: "1 on the pod that holds the plex.tv lease, 0 on the others; every pod serves regardless",
		}),
		ProxyConnections: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "clusterplex_proxy_connections",
			Help: "Open client connections proxied to Plex Media Server",
		}),
		PlexServing: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "clusterplex_plex_serving",
			Help: "1 while this pod's Plex answers for its library, 0 while it is withdrawn",
		}),
		PlexSessions: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "clusterplex_plex_sessions",
			Help: "Items this pod's Plex is playing to clients, from /status/sessions",
		}),
		PlexTranscodeSessions: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "clusterplex_plex_transcode_sessions",
			Help: "Of those, the ones it is transcoding",
		}),
		ProvisionRuns: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_provision_runs_total",
			Help: "Provisioner passes by result: converged, pending or error",
		}, []string{"result"}),
		LibraryAgentDrift: promauto.NewGaugeVec(prometheus.GaugeOpts{
			Name: "clusterplex_library_agent_drift",
			Help: "1 while a configured library is on another agent than its configured provider",
		}, []string{"library"}),
		ClustarrScans: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_clustarr_scans_total",
			Help: "Library scans sent because clustarr changed a file, by scope: folder or section",
		}, []string{"scope"}),
		ClustarrRefreshes: promauto.NewCounter(prometheus.CounterOpts{
			Name: "clusterplex_clustarr_refreshes_total",
			Help: "Item metadata refreshes sent because clustarr changed an item",
		}),
		SeedFiles: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_seed_files_total",
			Help: "Files the seeder wrote clustarr's streams and markers for into Plex, by outcome: seeded, unmatched or error",
		}, []string{"outcome"}),
		ProjectionMissingFiles: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_projection_missing_files_total",
			Help: "Gone files the projection's sweeps found, by action: removed (a row Plex scanned, taken off its item), revived (its file came back) or projected (a clustarr MediaFile naming a file that is not there, left)",
		}, []string{"action"}),
		ItemsTold: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_items_told_total",
			Help: "Items a pusher told the items route, by outcome: stored (new or changed), unchanged (already held as told) or deleted",
		}, []string{"outcome"}),
		ItemExtrasApplied: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "clusterplex_item_extras_applied_total",
			Help: "Rows of Plex the pushed item extras were written onto, by what asked: told (a push), refresh (Plex finished refreshing the item) or pass (the watcher's backstop)",
		}, []string{"trigger"}),
		LiveTVStaleGrabsEnded: promauto.NewCounter(prometheus.CounterOpts{
			Name: "clusterplex_livetv_stale_grabs_ended_total",
			Help: "Live TV grabs ended because no player watched them for plex.liveTV.staleGrabAfter: each held one of the device's tuners",
		}),
		ClustarrUnmappable: promauto.NewCounter(prometheus.CounterOpts{
			Name: "clusterplex_clustarr_unmappable_paths_total",
			Help: "clustarr file paths no pathMapping covers, dropped",
		}),
		ClustarrUncovered: promauto.NewCounter(prometheus.CounterOpts{
			Name: "clusterplex_clustarr_uncovered_paths_total",
			Help: "Mapped clustarr file paths no Plex library covers, dropped",
		}),
		ClustarrWatchSynced: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "clusterplex_clustarr_watch_synced",
			Help: "1 once the lease holder's clustarr watch has synced, 0 while it has not within its timeout",
		}),
	}
	metrics.Activity = activity.NewMonitor()
	prometheus.MustRegister(metrics.Activity)
	return tracer, metrics
}
