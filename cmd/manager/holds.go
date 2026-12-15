package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mediactl/clusterplex/pkg/mediaproxy"
	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

// holdsTimeout bounds the question to Plex: a proxy waits on the answer
// before it forwards a player's request.
const holdsTimeout = 3 * time.Second

// sessionLister is the part of this pod's Plex the holds endpoint reads.
type sessionLister interface {
	LiveSessions(ctx context.Context) ([]plexapi.LiveSession, error)
	TranscodeSessions(ctx context.Context) ([]string, error)
}

// holdsHandler answers the proxy's question: does this pod's Plex hold
// this session? A Live TV session lives only in the Plex that tuned it,
// and a transcode only in the Plex that started it, so a proxy in front
// of several asks each one rather than hashing (mediaproxy.RouteOf).
type holdsHandler struct {
	PMS sessionLister
}

func (h *holdsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	live := strings.TrimSpace(r.URL.Query().Get("live"))
	transcode := strings.TrimSpace(r.URL.Query().Get("transcode"))
	if (live == "") == (transcode == "") {
		http.Error(w, "one of live and transcode is required", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), holdsTimeout)
	defer cancel()

	var held bool
	if live != "" {
		sessions, err := h.PMS.LiveSessions(ctx)
		if err != nil {
			http.Error(w, "cannot ask Plex: "+err.Error(), http.StatusBadGateway)
			return
		}
		held = slices.ContainsFunc(sessions, func(s plexapi.LiveSession) bool {
			return s.Key == "/livetv/sessions/"+live
		})
	} else {
		ids, err := h.PMS.TranscodeSessions(ctx)
		if err != nil {
			http.Error(w, "cannot ask Plex: "+err.Error(), http.StatusBadGateway)
			return
		}
		held = slices.Contains(ids, transcode)
	}
	if !held {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// registerHolds adds the holds endpoint to the manager's HTTP server.
func (m *Manager) registerHolds(mux *http.ServeMux) {
	mux.Handle(mediaproxy.HoldsPath, &holdsHandler{PMS: managerPMS{m}})
}

// managerPMS reaches this pod's Plex as the server, built per call: the
// probe server starts before Plex's address is known.
type managerPMS struct{ m *Manager }

func (p managerPMS) client() *plexapi.Client {
	c := p.m.pms()
	c.HTTP = &http.Client{Timeout: holdsTimeout}
	return c
}

func (p managerPMS) LiveSessions(ctx context.Context) ([]plexapi.LiveSession, error) {
	return p.client().LiveSessions(ctx)
}

func (p managerPMS) TranscodeSessions(ctx context.Context) ([]string, error) {
	return p.client().TranscodeSessions(ctx)
}
