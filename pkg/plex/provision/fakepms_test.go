package provision_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

// fakePMS keeps providers, groups and sections the way PMS does, and
// records every write it is asked for.
type fakePMS struct {
	mu        sync.Mutex
	providers []plexapi.Provider
	groups    []plexapi.Group
	sections  []plexapi.Section
	prefs     map[string]map[string]string // section key -> its advanced settings
	writes    []string
	created   []url.Values // each section creation's query
	down      bool         // answer every call 502, as a Plex that is not up yet reads
	// refuse are provider URIs PMS answers 400 for, as it refuses a
	// provider of a type it does not support.
	refuse map[string]bool
}

func (f *fakePMS) server(t *testing.T) *plexapi.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return &plexapi.Client{BaseURL: srv.URL}
}

func (f *fakePMS) Writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...)
}

func (f *fakePMS) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	q := r.URL.Query()
	write := func() { f.writes = append(f.writes, r.Method+" "+r.URL.Path) }
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/media/providers/metadata":
		writeJSON(w, map[string]any{"MediaContainer": map[string]any{"MetadataAgentProvider": f.providers}})
	case r.Method == http.MethodPost && r.URL.Path == "/media/providers/metadata":
		write()
		uri := q.Get("uri")
		if f.refuse[uri] {
			http.Error(w, "The provider supports unsupported metadata types", http.StatusBadRequest)
			return
		}
		ident := identifierOf(uri)
		for _, p := range f.providers {
			if p.Identifier == ident {
				w.WriteHeader(http.StatusConflict)
				return
			}
		}
		f.providers = append(f.providers, plexapi.Provider{ID: 100 + len(f.providers), Identifier: ident, Title: ident, URI: uri})
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/media/providers/metadata/"):
		write()
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/media/providers/metadata/"))
		for i := range f.providers {
			if f.providers[i].ID == id {
				f.providers[i].URI = q.Get("uri")
			}
		}
	case r.Method == http.MethodGet && r.URL.Path == "/media/providers/metadata/group":
		writeJSON(w, map[string]any{"MediaContainer": map[string]any{"MetadataAgentProviderGroup": f.groups}})
	case r.Method == http.MethodPost && r.URL.Path == "/media/providers/metadata/group":
		write()
		f.groups = append(f.groups, plexapi.Group{ID: 200 + len(f.groups), Title: q.Get("title"), PrimaryIdentifier: q.Get("primaryIdentifier")})
	case r.Method == http.MethodGet && r.URL.Path == "/library/sections/all":
		writeJSON(w, map[string]any{"MediaContainer": map[string]any{"Directory": f.sections}})
	case r.Method == http.MethodPost && r.URL.Path == "/library/sections/all":
		write()
		f.created = append(f.created, q)
		typ := map[string]string{"1": "movie", "2": "show", "8": "artist"}[q.Get("type")]
		var locs []plexapi.Location
		for _, l := range q["locations"] {
			locs = append(locs, plexapi.Location{Path: l})
		}
		key := strconv.Itoa(len(f.sections) + 1)
		if f.prefs == nil {
			f.prefs = map[string]map[string]string{}
		}
		f.prefs[key] = newSectionPrefs(typ)
		f.sections = append(f.sections, plexapi.Section{
			Key: key, Type: typ,
			Title: q.Get("name"), Agent: q.Get("agent"), Language: q.Get("language"), Location: locs,
		})
	case strings.HasPrefix(r.URL.Path, "/library/sections/") && strings.HasSuffix(r.URL.Path, "/prefs"):
		key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/library/sections/"), "/prefs")
		if r.Method == http.MethodGet {
			var settings []map[string]string
			for id, v := range f.prefs[key] {
				settings = append(settings, map[string]string{"id": id, "value": v})
			}
			writeJSON(w, map[string]any{"MediaContainer": map[string]any{"Setting": settings}})
			return
		}
		f.writes = append(f.writes, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		for id := range q {
			v := q.Get(id)
			if old := f.prefs[key][id]; old == "true" || old == "false" { // PMS reads a bool back as a word
				v = map[string]string{"0": "false", "1": "true"}[v]
			}
			f.prefs[key][id] = v
		}
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/library/sections/"):
		key := strings.TrimPrefix(r.URL.Path, "/library/sections/")
		if q.Has("name") {
			// A rename, recorded with what it sent.
			f.writes = append(f.writes, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		} else {
			write()
		}
		if !q.Has("agent") { // PMS refuses an edit without agent
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for i := range f.sections {
			if f.sections[i].Key == key {
				f.sections[i].Agent = q.Get("agent")
				if q.Has("name") {
					f.sections[i].Title = q.Get("name")
				}
			}
		}
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/refresh"):
		f.writes = append(f.writes, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	default:
		http.Error(w, fmt.Sprintf("fake PMS: unexpected %s %s", r.Method, r.URL.Path), http.StatusTeapot)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// identifierOf is what the fixture roots below declare for a URI: the
// last path element names it.
func identifierOf(uri string) string {
	return "tv.plex.agents.custom.clustarr." + uri[strings.LastIndex(uri, "/")+1:]
}

// newSectionPrefs are the settings live PMS gives a new section of each
// type (2026-10-01, 2026-10-28): a show has intro detection and season
// titles, a movie neither.
func newSectionPrefs(typ string) map[string]string {
	p := map[string]string{
		"enableBIFGeneration":           "true",
		"enableCreditsMarkerGeneration": "true",
		"enableAdMarkerGeneration":      "1",
		"enableVoiceActivityGeneration": "true",
		"enableLoudnessAnalysis":        "true",
		"enableCinemaTrailers":          "true",
	}
	if typ == "show" {
		p["enableIntroMarkerGeneration"] = "true"
		p["useSeasonTitles"] = "false"
	}
	return p
}
