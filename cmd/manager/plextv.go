package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mediactl/clusterplex/pkg/logging"
	plexprefs "github.com/mediactl/clusterplex/pkg/plex/prefs"
)

// PlexTVPrefix is where this server relays plex.tv's sharing API to the
// holder of its token (clustarr's plex users design, as amended 2026-12-03):
// clustarr's manager owns its PlexUsers end to end and shares the server
// through here, so plex.tv is reached from cluster-plex alone, and cluster-
// plex reconciles no clustarr resource.
//
// A route is plex.tv's own path under the prefix, answered as plex.tv
// answers it. Only the calls sharing a server takes are relayed:
//
//	GET    /api/users                                    the owner's friends and their shares
//	GET    /api/invites/requested                        the pending invites
//	DELETE /api/invites/requested/{id}                   cancel one
//	GET    /api/servers/{machine}                        the server's sections, with plex.tv's ids
//	POST   /api/servers/{machine}/shared_servers         invite someone
//	GET    /api/servers/{machine}/shared_servers/{id}    a share's sections
//	PUT    /api/servers/{machine}/shared_servers/{id}    set them
//	DELETE /api/servers/{machine}/shared_servers/{id}    remove the share
//	PUT    /api/v2/sharings/{id}                         a friend's features and filters
//	GET    /api/v2/user                                  the owner's account
//
// and the two lists that say whose a token a client sent the server is
// (pkg/plex/accounts, for the cloud catalogue in a search), which this
// server's own pods read through here:
//
//	GET    /api/v2/server/access_tokens                  the tokens with access to the server
//	GET    /api/v2/home/users                            the members of the owner's Plex Home
//
// {machine} must be this server's id, ProcessedMachineIdentifier (what Plex's
// GET / and plex.tv name it; Preferences.xml's MachineIdentifier is a UUID
// that is not). The caller's X-Plex-Token must be the
// server's own plex.tv token -- checked on every hop, a forwarded request
// too -- and plex.tv is asked with that token by the plex.tv lease holder
// alone; another pod forwards to it. Nothing is relayed under
// block-plex-tv.
const PlexTVPrefix = "/api/v1/plextv"

const (
	// defaultPlexTV is plex.tv's address.
	defaultPlexTV = "https://plex.tv"
	// plexTVRequestLimit caps a request's body (an invite is a few hundred
	// bytes); plexTVAnswerLimit an answer's (a friend list is a row a user).
	plexTVRequestLimit = 1 << 20
	plexTVAnswerLimit  = 8 << 20
	plexTVTimeout      = 30 * time.Second
)

// plexTVRoutes are the relayed calls, as plex.tv's paths.
var plexTVRoutes = []string{
	"GET /api/users",
	"GET /api/invites/requested",
	"DELETE /api/invites/requested/{id}",
	"GET /api/servers/{machine}",
	"POST /api/servers/{machine}/shared_servers",
	"GET /api/servers/{machine}/shared_servers/{id}",
	"PUT /api/servers/{machine}/shared_servers/{id}",
	"DELETE /api/servers/{machine}/shared_servers/{id}",
	"PUT /api/v2/sharings/{id}",
	"GET /api/v2/user",
	"GET /api/v2/server/access_tokens",
	"GET /api/v2/home/users",
}

func (m *Manager) registerPlexTV(mux *http.ServeMux) {
	for _, route := range plexTVRoutes {
		method, path, _ := strings.Cut(route, " ")
		mux.HandleFunc(method+" "+PlexTVPrefix+path, m.relayPlexTV)
	}
}

// onlineToken is the server's plex.tv token: PlexOnlineToken alone, never
// the local admin token plexToken falls back to, which plex.tv does not
// take.
func (m *Manager) onlineToken() string {
	token, err := plexprefs.Value(m.Config.PreferencesFile(), "PlexOnlineToken")
	if err != nil {
		return ""
	}
	return token
}

// plexTVPref is a value of Preferences.xml, empty when it cannot be read.
func (m *Manager) plexTVPref(name string) string {
	v, err := plexprefs.Value(m.Config.PreferencesFile(), name)
	if err != nil {
		return ""
	}
	return v
}

func (m *Manager) relayPlexTV(w http.ResponseWriter, r *http.Request) {
	log := logging.SubsystemLogger(m.Logger, "plextv")
	if m.Config.BlockPlexTV {
		http.Error(w, "this deployment keeps away from plex.tv (block-plex-tv)", http.StatusServiceUnavailable)
		return
	}
	own := m.onlineToken()
	if own == "" {
		http.Error(w, "the server holds no plex.tv token (it is not claimed)", http.StatusServiceUnavailable)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Plex-Token")), []byte(own)) != 1 {
		http.Error(w, "the server's X-Plex-Token is required", http.StatusUnauthorized)
		return
	}
	if id := r.PathValue("id"); id != "" {
		if _, err := strconv.ParseInt(id, 10, 64); err != nil {
			http.Error(w, "the id is not a number", http.StatusBadRequest)
			return
		}
	}
	if machine := r.PathValue("machine"); machine != "" {
		mine := m.plexTVPref("ProcessedMachineIdentifier")
		if mine == "" {
			http.Error(w, "the server's ProcessedMachineIdentifier is not known yet", http.StatusServiceUnavailable)
			return
		}
		if machine != mine {
			http.Error(w, "only this server's sharing is relayed", http.StatusForbidden)
			return
		}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, plexTVRequestLimit))
	if err != nil {
		http.Error(w, "read the request: "+err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), plexTVTimeout)
	defer cancel()

	holder := m.holdsLease()
	var target string
	if holder {
		base := m.plexTVURL
		if base == "" {
			base = defaultPlexTV
		}
		target = strings.TrimRight(base, "/") + strings.TrimPrefix(r.URL.Path, PlexTVPrefix)
	} else {
		if r.Header.Get(forwardedHeader) != "" {
			http.Error(w, "this pod does not hold the plex.tv lease (it moved); try again", http.StatusConflict)
			return
		}
		addr, err := m.holderAPI(ctx)
		if err != nil {
			http.Error(w, "no plex.tv lease holder to relay through: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		target = addr + r.URL.Path
	}
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, h := range []string{"Accept", "Content-Type"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	req.Header.Set("X-Plex-Token", own)
	if holder {
		req.Header.Set("X-Plex-Product", "cluster-plex")
		if id := m.plexTVPref("ProcessedMachineIdentifier"); id != "" {
			req.Header.Set("X-Plex-Client-Identifier", id)
		}
	} else {
		req.Header.Set(forwardedHeader, "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Warn("relay to plex.tv", "route", r.Pattern, "err", err)
		http.Error(w, "plex.tv: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, plexTVAnswerLimit+1))
	if err == nil && len(answer) > plexTVAnswerLimit {
		err = errors.New("the answer is larger than the relay takes")
	}
	if err != nil {
		http.Error(w, "plex.tv: "+err.Error(), http.StatusBadGateway)
		return
	}
	if r.Method != http.MethodGet || resp.StatusCode >= 300 {
		log.Info("relayed to plex.tv", "route", r.Pattern, "status", resp.StatusCode, "forwarded", !holder)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(answer)
}
