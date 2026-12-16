package main

import (
	"net/http"
	"net/http/pprof"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// probeHandler serves the Kubernetes probes and Prometheus metrics.
func (m *Manager) probeHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	m.registerResolve(mux)
	m.registerHolds(mux)
	m.registerMaintenance(mux)
	m.registerScan(mux)
	m.registerLibrary(mux)
	m.registerConfig(mux)
	m.registerActivity(mux)
	m.registerPlexTV(mux)
	if m.Config.Pprof {
		registerPprof(mux)
	}

	// Liveness: is the manager itself responsive?
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// Readiness: may traffic and jobs be sent to this pod?
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.RLock()
		// A pod that serves Plex is only ready when Plex is answering. Plex
		// holds its port from the moment it starts and 503s everything until
		// it has finished, and it can abort and stay that way, so having a
		// role is not evidence that this pod can serve.
		ready := m.isReady && (!m.runsPlex || m.plexServing)
		m.mu.RUnlock()
		if !ready {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready"))
	})

	// Startup: has this pod settled into a role?
	mux.HandleFunc("/startupz", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.RLock()
		starting := m.isStarting
		m.mu.RUnlock()
		if starting {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

// registerPprof serves Go's profiles of this process: the heap and what
// allocates, a CPU profile over ?seconds=, the goroutines. The manager's
// mux is its own, so importing net/http/pprof registers nothing by itself.
// The process's command line is left out: nothing reads it from here.
func registerPprof(mux *http.ServeMux) {
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
}
