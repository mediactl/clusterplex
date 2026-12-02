package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/mediactl/clusterplex/pkg/logging"
	"github.com/mediactl/clusterplex/pkg/plexextras"
)

// ItemsPath is where whoever knows it tells cluster-plex what Plex holds
// of an item that no metadata agent can set (the 2026-12-02
// pushed-item-extras design): PUT a batch of items, each found by the
// guids its Plex rows may carry. What was told is kept in the library
// database, written onto Plex's rows at once, and put back after every
// refresh that erases it. Every pod serves it: the state is shared.
const ItemsPath = "/api/v1/items"

const (
	// itemsBodyLimit caps one request: a library of 50,000 items told at
	// once is under it.
	itemsBodyLimit = 16 << 20
	itemsTimeout   = 2 * time.Minute
)

// itemExtras is what the manager needs of plexextras.Store: the route
// stores and applies, and the lease holder's watcher puts a row back after
// Plex refreshed it (clustarrwatch.Extras).
type itemExtras interface {
	Write(ctx context.Context, source string, w plexextras.Write) (plexextras.Result, error)
	ApplySection(ctx context.Context, section int64) (int64, error)
	ApplyRow(ctx context.Context, section, item int64) (int64, error)
}

// itemsAnswer is a write's answer: what it did to the store, and how many
// of Plex's rows changed for it. A write is stored whether or not the
// apply after it worked: ApplyError says when it did not, and the
// watcher's pass applies it later.
type itemsAnswer struct {
	plexextras.Result
	Applied    int64  `json:"applied"`
	ApplyError string `json:"applyError,omitempty"`
}

func (m *Manager) registerItems(mux *http.ServeMux) {
	mux.HandleFunc(ItemsPath, m.handleItems)
}

func (m *Manager) handleItems(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", http.MethodPut)
		http.Error(w, "use PUT", http.StatusMethodNotAllowed)
		return
	}
	if m.extras == nil {
		http.Error(w, "no library database to keep items in", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), itemsTimeout)
	defer cancel()
	if !m.mayTellItems(ctx, r.Header.Get("X-Plex-Token")) {
		http.Error(w, "a valid X-Plex-Token is required", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query()
	source := q.Get("source")
	if source == "" {
		source = plexextras.DefaultSource
	}
	var replace bool
	if v := q.Get("replace"); v != "" {
		var err error
		if replace, err = strconv.ParseBool(v); err != nil {
			http.Error(w, "replace is true or false", http.StatusBadRequest)
			return
		}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, itemsBodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "the request is larger than "+strconv.Itoa(itemsBodyLimit)+" bytes; send the items in several", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "read the request: "+err.Error(), http.StatusBadRequest)
		return
	}
	var write plexextras.Write
	if err := json.Unmarshal(body, &write); err != nil {
		http.Error(w, "the request is not the items document: "+err.Error(), http.StatusBadRequest)
		return
	}
	write.Replace = replace

	log := logging.SubsystemLogger(m.Logger, "items")
	res, err := m.extras.Write(ctx, source, write)
	switch {
	case errors.Is(err, plexextras.ErrInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		log.Warn("store the items a pusher told", "source", source, "items", len(write.Items), "err", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := itemsAnswer{Result: res}
	if res.Changed() {
		// At once, so a changed rating shows without waiting for the
		// watcher's pass. Only the sections the projection owns are
		// written, as that pass writes them.
		var errs []error
		for key := range m.provisionedKeys(ctx) {
			section, err := strconv.ParseInt(key, 10, 64)
			if err != nil {
				continue
			}
			n, err := m.extras.ApplySection(ctx, section)
			out.Applied += n
			if err != nil {
				errs = append(errs, err)
			}
		}
		if err := errors.Join(errs...); err != nil {
			out.ApplyError = err.Error()
			log.Warn("apply the items a pusher told; the next pass applies them", "source", source, "err", err)
		}
		log.Info("items told", "source", source, "revision", res.Revision, "stored", res.Stored,
			"unchanged", res.Unchanged, "deleted", res.Deleted, "replace", replace, "rowsWritten", out.Applied)
	}
	m.Metrics.ItemsTold.WithLabelValues("stored").Add(float64(res.Stored))
	m.Metrics.ItemsTold.WithLabelValues("unchanged").Add(float64(res.Unchanged))
	m.Metrics.ItemsTold.WithLabelValues("deleted").Add(float64(res.Deleted))
	m.Metrics.ItemExtrasApplied.WithLabelValues("told").Add(float64(out.Applied))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// mayTellItems reports whether token may write the library's items: the
// server's own token, compared here so a push needs no answer from Plex,
// else one Plex accepts for the library, as a scan's caller is checked.
func (m *Manager) mayTellItems(ctx context.Context, token string) bool {
	if m.tokenValid != nil {
		return m.tokenValid(ctx, token)
	}
	if token == "" {
		return false
	}
	if own := m.plexToken(); own != "" && subtle.ConstantTimeCompare([]byte(token), []byte(own)) == 1 {
		return true
	}
	return m.validToken(ctx, token)
}
