package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	"github.com/mediactl/clusterplex/pkg/logging"
	"github.com/mediactl/clusterplex/pkg/plexproject"
	"github.com/mediactl/clusterplex/pkg/plexpush"
)

// LibraryPrefix is where a library's owner posts it (the 2026-12-02
// pushed-library design), in place of cluster-plex reading the owner's
// resources:
//
//	PUT    /api/v1/library/files/{id}   one file: where it is, its tracks, the items it is on
//	DELETE /api/v1/library/files/{id}   the file is gone
//	PUT    /api/v1/library/items        items' ratings, and "what the provider answers changed"
//	POST   /api/v1/library/sync         the owner's whole library by id and version; answers what to post
//
// The handlers call the projection as the watcher did; Plex's own rows,
// which carry each file's id and the version it was last applied at, are
// the only record kept. The work is the lease holder's, which has the
// sections, their locks and the pace of refreshes; any other pod forwards
// to it, as a scan does.
const LibraryPrefix = "/api/v1/library/"

const (
	// libraryBodyLimit caps one request. A file's document is a few
	// kilobytes; a sync of 100,000 files is under it.
	libraryBodyLimit = 32 << 20
	libraryTimeout   = 5 * time.Minute
)

// pushedLibrary is what the routes need of the holder's watcher.
type pushedLibrary interface {
	ApplyPushed(ctx context.Context, id, path string, build func(mapped string) ([]plexproject.Change, error)) (clustarrwatch.PushedFile, error)
	RemovePushed(ctx context.Context, id string) (int, error)
	TellItems(ctx context.Context, items []clustarrwatch.PushedItem) (clustarrwatch.PushedItems, error)
	SyncPushed(ctx context.Context, files []clustarrwatch.SyncedFile, force bool) (clustarrwatch.PushedSync, error)
	SyncWanted() bool
	// The dry runs (?dryRun=true), answered under watch too: read-only.
	PlanPushed(ctx context.Context, id, path string, build func(mapped string) ([]plexproject.Change, error)) (clustarrwatch.PlannedFile, error)
	PlanItems(ctx context.Context, items []clustarrwatch.PushedItem) (clustarrwatch.PlannedItems, error)
	PlanSync(ctx context.Context, files []clustarrwatch.SyncedFile, force bool) (clustarrwatch.PlannedSync, error)
}

func (m *Manager) registerLibrary(mux *http.ServeMux) {
	mux.HandleFunc("PUT "+LibraryPrefix+"files/{id}", m.library(m.putLibraryFile, m.planLibraryFile))
	mux.HandleFunc("DELETE "+LibraryPrefix+"files/{id}", m.library(m.deleteLibraryFile, nil))
	mux.HandleFunc("PUT "+LibraryPrefix+"items", m.library(m.putLibraryItems, m.planLibraryItems))
	mux.HandleFunc("POST "+LibraryPrefix+"sync", m.library(m.postLibrarySync, m.planLibrarySync))
}

// libraryHandler does one route's work on the holder: it answers the
// result to encode, or an error the wrapper maps to a status.
type libraryHandler func(ctx context.Context, lib pushedLibrary, r *http.Request, body []byte) (any, error)

// library wraps a route: the mode, the token, the body's cap, the hop to
// the lease holder, and the errors' statuses. Every answer carries
// syncWanted, the watcher's ask of the pusher for a sync.
//
// With ?dryRun=true the route answers dry instead of h, whatever the mode:
// the same request and checks, what h would do answered from Plex's rows
// and nothing written, under watch as under push. Without it a deployment
// that is not pushed answers 409. A route with no dry handler refuses the
// parameter.
func (m *Manager) library(h, dry libraryHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dryRun := false
		if v := r.URL.Query().Get("dryRun"); v != "" {
			var err error
			if dryRun, err = strconv.ParseBool(v); err != nil {
				http.Error(w, "dryRun is true or false", http.StatusBadRequest)
				return
			}
			if dryRun && dry == nil {
				http.Error(w, "this route has no dry run", http.StatusBadRequest)
				return
			}
		}
		if dryRun {
			h = dry
		} else if !m.Config.Clustarr.Pushed() {
			http.Error(w, clustarrwatch.ErrNotPushed.Error(), http.StatusConflict)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), libraryTimeout)
		defer cancel()
		forwarded := r.Header.Get(forwardedHeader) != ""
		// A forwarded request was checked by the pod that forwarded it.
		if !forwarded && !m.mayWriteLibrary(ctx, r.Header.Get("X-Plex-Token")) {
			http.Error(w, "a valid X-Plex-Token is required", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, libraryBodyLimit))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "the request is larger than "+strconv.Itoa(libraryBodyLimit)+" bytes", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "read the request: "+err.Error(), http.StatusBadRequest)
			return
		}
		lib := m.pushedLibrary()
		if lib == nil {
			if m.holdsLease() {
				http.Error(w, clustarrwatch.ErrNotRunning.Error(), http.StatusServiceUnavailable)
				return
			}
			if forwarded {
				http.Error(w, "this pod does not hold the lease (it moved); try again", http.StatusConflict)
				return
			}
			m.forwardLibrary(ctx, w, r, body)
			return
		}
		out, err := h(ctx, lib, r, body)
		if err != nil {
			status := libraryStatus(err)
			if status >= http.StatusInternalServerError {
				logging.SubsystemLogger(m.Logger, "library").Warn("a pushed library call failed", "route", r.Method+" "+r.URL.Path, "err", err)
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		answer := withSyncWanted(out, lib.SyncWanted())
		if dryRun {
			answer["dryRun"] = true
		}
		_ = json.NewEncoder(w).Encode(answer)
	}
}

// libraryStatus is the status an error of the routes answers with.
func libraryStatus(err error) int {
	switch {
	case errors.Is(err, plexpush.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, clustarrwatch.ErrNoMapping), errors.Is(err, clustarrwatch.ErrNoLibrary):
		return http.StatusUnprocessableEntity
	case errors.Is(err, clustarrwatch.ErrNotPushed), errors.Is(err, clustarrwatch.ErrSyncRefused):
		return http.StatusConflict
	case errors.Is(err, clustarrwatch.ErrNotRunning), errors.Is(err, clustarrwatch.ErrNotSynced):
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// withSyncWanted is a route's answer with the watcher's ask beside it.
func withSyncWanted(out any, wanted bool) map[string]any {
	m := map[string]any{}
	if b, err := json.Marshal(out); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	m["syncWanted"] = wanted
	return m
}

// pushedLibrary is the holder's watcher, nil on a pod that runs none.
func (m *Manager) pushedLibrary() pushedLibrary {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.pushed != nil {
		return m.pushed
	}
	if m.watcher != nil && m.stopLeader != nil {
		return m.watcher
	}
	return nil
}

// forwardLibrary sends the request on to the lease holder and relays its
// answer.
func (m *Manager) forwardLibrary(ctx context.Context, w http.ResponseWriter, r *http.Request, body []byte) {
	addr, err := m.holderAPI(ctx)
	if err != nil {
		http.Error(w, "no lease holder to take the library: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, addr+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	req.Header.Set(forwardedHeader, "1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, "forward to the lease holder: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, libraryBodyLimit))
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(answer)
}

// mayWriteLibrary reports whether token may write the library: the
// server's own token, compared here so a post needs no answer from Plex,
// else one Plex accepts for the library, as a scan's caller is checked.
func (m *Manager) mayWriteLibrary(ctx context.Context, token string) bool {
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

// fileDocument is a file route's document, checked before any library is
// asked about the path, so an invalid document is a 400 wherever its file
// is.
func fileDocument(r *http.Request, body []byte) (string, plexpush.File, error) {
	id := r.PathValue("id")
	var doc plexpush.File
	if err := json.Unmarshal(body, &doc); err != nil {
		return id, doc, errors.Join(plexpush.ErrInvalid, err)
	}
	_, err := doc.Changes(id, doc.Path)
	return id, doc, err
}

func (m *Manager) putLibraryFile(ctx context.Context, lib pushedLibrary, r *http.Request, body []byte) (any, error) {
	id, doc, err := fileDocument(r, body)
	if err != nil {
		return nil, err
	}
	return lib.ApplyPushed(ctx, id, doc.Path, func(mapped string) ([]plexproject.Change, error) {
		return doc.Changes(id, mapped)
	})
}

// planLibraryFile answers {"dryRun":true,"plan":{...}}: what putLibraryFile
// would do, read from Plex and written nowhere.
func (m *Manager) planLibraryFile(ctx context.Context, lib pushedLibrary, r *http.Request, body []byte) (any, error) {
	id, doc, err := fileDocument(r, body)
	if err != nil {
		return nil, err
	}
	plan, err := lib.PlanPushed(ctx, id, doc.Path, func(mapped string) ([]plexproject.Change, error) {
		return doc.Changes(id, mapped)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"plan": plan}, nil
}

func (m *Manager) deleteLibraryFile(ctx context.Context, lib pushedLibrary, r *http.Request, _ []byte) (any, error) {
	id := r.PathValue("id")
	if !plexpush.ValidFileID(id) {
		return nil, errors.Join(plexpush.ErrInvalid, errors.New("not a file id: "+id))
	}
	n, err := lib.RemovePushed(ctx, id)
	return map[string]int{"removed": n}, err
}

func itemsDocument(body []byte) ([]clustarrwatch.PushedItem, error) {
	var doc plexpush.Items
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errors.Join(plexpush.ErrInvalid, err)
	}
	if err := doc.Validate(); err != nil {
		return nil, err
	}
	items := make([]clustarrwatch.PushedItem, 0, len(doc.Items))
	for _, it := range doc.Items {
		rating, rated := it.Rated()
		items = append(items, clustarrwatch.PushedItem{GUIDs: it.GUIDs, Rating: rating, Rated: rated, Refresh: it.Refresh})
	}
	return items, nil
}

func (m *Manager) putLibraryItems(ctx context.Context, lib pushedLibrary, _ *http.Request, body []byte) (any, error) {
	items, err := itemsDocument(body)
	if err != nil {
		return nil, err
	}
	return lib.TellItems(ctx, items)
}

func (m *Manager) planLibraryItems(ctx context.Context, lib pushedLibrary, _ *http.Request, body []byte) (any, error) {
	items, err := itemsDocument(body)
	if err != nil {
		return nil, err
	}
	return lib.PlanItems(ctx, items)
}

// syncDocument is a sync's files and its force flag, checked.
func syncDocument(r *http.Request, body []byte) ([]clustarrwatch.SyncedFile, bool, error) {
	var doc plexpush.Sync
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, false, errors.Join(plexpush.ErrInvalid, err)
	}
	if err := doc.Validate(); err != nil {
		return nil, false, err
	}
	force := false
	if v := r.URL.Query().Get("force"); v != "" {
		var err error
		if force, err = strconv.ParseBool(v); err != nil {
			return nil, false, errors.Join(plexpush.ErrInvalid, errors.New("force is true or false"))
		}
	}
	files := make([]clustarrwatch.SyncedFile, 0, len(doc.Files))
	for _, f := range doc.Files {
		files = append(files, clustarrwatch.SyncedFile{ID: f.ID, Version: f.Version, UIDs: plexpush.UIDs(f.ID, f.Keys)})
	}
	return files, force, nil
}

func (m *Manager) postLibrarySync(ctx context.Context, lib pushedLibrary, r *http.Request, body []byte) (any, error) {
	files, force, err := syncDocument(r, body)
	if err != nil {
		return nil, err
	}
	out, err := lib.SyncPushed(ctx, files, force)
	if err == nil {
		logging.SubsystemLogger(m.Logger, "library").Info("library synced", "files", len(files),
			"needed", len(out.Needed), "current", out.Current, "rowsRemoved", out.Deleted, "force", force)
	}
	return out, err
}

func (m *Manager) planLibrarySync(ctx context.Context, lib pushedLibrary, r *http.Request, body []byte) (any, error) {
	files, force, err := syncDocument(r, body)
	if err != nil {
		return nil, err
	}
	return lib.PlanSync(ctx, files, force)
}
