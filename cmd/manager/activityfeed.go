package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/mediactl/clusterplex/pkg/logging"
	"github.com/mediactl/clusterplex/pkg/plex/activity/feed"
)

// ActivityPath is where clustarr reads what each account played, marked
// and rated (its recommender design, 2026-12-16, §8): the rows of Plex's
// metadata_item_views and metadata_item_settings past ?after=<cursor>, at
// most ?limit= of each, for ?account=<id> alone when it is given. It only
// reads, so any pod answers it.
const ActivityPath = "/api/v1/activity"

const activityTimeout = 30 * time.Second

func (m *Manager) registerActivity(mux *http.ServeMux) {
	mux.HandleFunc("GET "+ActivityPath, m.handleActivity)
}

func (m *Manager) handleActivity(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), activityTimeout)
	defer cancel()
	if !m.mayWriteLibrary(ctx, r.Header.Get("X-Plex-Token")) {
		http.Error(w, "a valid X-Plex-Token is required", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query()
	after, err := feed.ParseCursor(q.Get("after"))
	if err != nil {
		http.Error(w, "after is a cursor a page answered, or empty", http.StatusBadRequest)
		return
	}
	var account int64
	if v := q.Get("account"); v != "" {
		if account, err = strconv.ParseInt(v, 10, 64); err != nil || account <= 0 {
			http.Error(w, "account is an account's id on this server", http.StatusBadRequest)
			return
		}
	}
	limit := feed.DefaultLimit
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit <= 0 {
			http.Error(w, "limit is a positive number", http.StatusBadRequest)
			return
		}
	}
	if m.pool == nil {
		http.Error(w, "the library database is not configured", http.StatusServiceUnavailable)
		return
	}
	page, err := feed.Read(ctx, m.pool, after, account, limit)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		logging.SubsystemLogger(m.Logger, "activity").Warn("the activity feed was not read", "err", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}
