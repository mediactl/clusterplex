package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

// declaredPMS is as much of Plex as a declaration touches: providers,
// agents, sections with their settings, and the server's settings.
type declaredPMS struct {
	mu        sync.Mutex
	providers []plexapi.Provider
	groups    []plexapi.Group
	sections  []plexapi.Section
	prefs     map[string]plexapi.ServerPref
	refuse    map[string]bool
	writes    []string
}

func (f *declaredPMS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	answer := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": v})
	}
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	}
	switch p := r.URL.Path; {
	case p == "/:/prefs" && r.Method == http.MethodGet:
		var s []map[string]any
		for id, v := range f.prefs {
			s = append(s, map[string]any{"id": id, "value": v.Value, "default": v.Default})
		}
		answer(map[string]any{"Setting": s})
	case p == "/:/prefs" && r.Method == http.MethodPut:
		for id := range q {
			pref := f.prefs[id]
			pref.Value = q.Get(id)
			f.prefs[id] = pref
		}
	case p == "/media/providers/metadata" && r.Method == http.MethodGet:
		answer(map[string]any{"MetadataAgentProvider": f.providers})
	case p == "/media/providers/metadata" && r.Method == http.MethodPost:
		uri := q.Get("uri")
		if f.refuse[uri] {
			http.Error(w, "The provider supports unsupported metadata types", http.StatusBadRequest)
			return
		}
		f.providers = append(f.providers, plexapi.Provider{ID: 100 + len(f.providers), Identifier: identOf(uri), URI: uri})
	case p == "/media/providers/metadata/group" && r.Method == http.MethodGet:
		answer(map[string]any{"MetadataAgentProviderGroup": f.groups})
	case p == "/media/providers/metadata/group" && r.Method == http.MethodPost:
		f.groups = append(f.groups, plexapi.Group{ID: 200 + len(f.groups), Title: q.Get("title"), PrimaryIdentifier: q.Get("primaryIdentifier")})
	case p == "/library/sections/all" && r.Method == http.MethodGet:
		answer(map[string]any{"Directory": f.sections})
	case p == "/library/sections/all" && r.Method == http.MethodPost:
		typ := map[string]string{"1": "movie", "2": "show", "8": "artist"}[q.Get("type")]
		var locs []plexapi.Location
		for _, l := range q["locations"] {
			locs = append(locs, plexapi.Location{Path: l})
		}
		f.sections = append(f.sections, plexapi.Section{Key: strconv.Itoa(10 + len(f.sections)), Type: typ, Title: q.Get("name"), Agent: q.Get("agent"), Location: locs})
	case r.Method == http.MethodPut && strings.HasPrefix(p, "/library/sections/") && !strings.HasSuffix(p, "/prefs"):
		key := strings.TrimPrefix(p, "/library/sections/")
		for i := range f.sections {
			if f.sections[i].Key == key {
				if q.Has("name") {
					f.sections[i].Title = q.Get("name")
				}
				f.sections[i].Agent = q.Get("agent")
			}
		}
	case strings.HasSuffix(p, "/prefs") && strings.HasPrefix(p, "/library/sections/"):
		if r.Method == http.MethodGet {
			answer(map[string]any{"Setting": []map[string]string{{"id": "useSeasonTitles", "value": "false"}}})
		}
	default:
		http.Error(w, fmt.Sprintf("declaredPMS: unexpected %s %s", r.Method, p), http.StatusTeapot)
	}
}

func identOf(uri string) string {
	return "tv.plex.agents.custom.clustarr." + map[string]string{"/plex/movies": "movies", "/plex/tv": "tv"}[uri[strings.LastIndex(uri, "/plex/"):]]
}

func (f *declaredPMS) pref(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prefs[name].Value
}

// declaredManager is a lease holder whose Plex is f, its config volume a
// temporary directory, clustarr's /data/media mapped to /media.
func declaredManager(t *testing.T, f *declaredPMS) (*Manager, string) {
	t.Helper()
	pms := httptest.NewServer(f)
	t.Cleanup(pms.Close)
	roots := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"MediaProvider":{"identifier":"`+identOf(r.URL.Path)+`","title":"Clustarr"}}`)
	}))
	t.Cleanup(roots.Close)
	m := newTestManager()
	m.Config.PlexDir = t.TempDir()
	m.Config.Clustarr.PathMappings = []clustarrwatch.Mapping{{Clustarr: "/data/media", Plex: "/media"}}
	m.plexAddr = strings.TrimPrefix(pms.URL, "http://")
	m.tokenValid = func(context.Context, string) bool { return true }
	_, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	m.stopLeader = cancel
	return m, roots.URL
}

func declaration(roots string) string {
	return `{"hash":"h1","preferences":[{"name":"FriendlyName","value":"Cluster Plex"},{"name":"logDebug","value":"0"}],
	 "providers":[{"uri":"` + roots + `/plex/movies"},{"uri":"` + roots + `/plex/tv"}],
	 "libraries":[
	  {"name":"Movies","formerNames":["Clustarr Movies"],"type":"movie","provider":"tv.plex.agents.custom.clustarr.movies","language":"en-US","locations":["/data/media/movies"]},
	  {"name":"TV Shows","type":"show","provider":"tv.plex.agents.custom.clustarr.tv","language":"en-US","locations":["/data/media/tv"],
	   "preferences":[{"name":"useSeasonTitles","value":"1"}]}]}`
}

func decode(t *testing.T, rr *httptest.ResponseRecorder) configResult {
	t.Helper()
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var res configResult
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &res))
	return res
}

// TestADeclarationIsPlannedAppliedKeptAndReleased: a dry run plans from
// Plex and writes nothing; the put keeps the declaration on the config
// volume, provisions it and holds the server's preferences to it; it then
// replaces the values; an unchanged put is answered from the last; a
// release forgets it and deletes nothing.
func TestADeclarationIsPlannedAppliedKeptAndReleased(t *testing.T) {
	f := &declaredPMS{
		sections: []plexapi.Section{
			{Key: "3", Type: "movie", Title: "Clustarr Movies", Agent: "tv.plex.agents.movie", Location: []plexapi.Location{{Path: "/media/movies"}}},
			{Key: "69", Type: "artist", Title: "Audio Books", Agent: "tv.plex.agents.nfo.music"},
		},
		prefs: map[string]plexapi.ServerPref{"FriendlyName": {Value: "old", Default: "host"}, "logDebug": {Value: "1", Default: "0"}, "ButlerStartHour": {Value: "8", Default: "2"}},
	}
	m, roots := declaredManager(t, f)
	m.Config.Preferences = map[string]string{"FriendlyName": "From Values"}

	plan := decode(t, call(m, http.MethodPut, ConfigPath+"?dryRun=true", declaration(roots)))
	assert.True(t, plan.DryRun)
	assert.Empty(t, f.writes, "a plan writes nothing")
	assert.Equal(t, sourceValues, plan.Source)
	assert.Contains(t, plan.Plan, `rename section 3 from "Clustarr Movies" to "Movies"`)
	assert.Contains(t, plan.Plan, `set preference FriendlyName from "old" to "Cluster Plex"`)
	assert.Equal(t, []string{"Audio Books"}, plan.Undeclared, "a section under a former title is the library's")
	_, err := os.Stat(filepath.Join(m.Config.PlexDir, "cluster-plex", "declaration.json"))
	assert.ErrorIs(t, err, os.ErrNotExist, "a plan keeps nothing")

	res := decode(t, call(m, http.MethodPut, ConfigPath, declaration(roots)))
	assert.Equal(t, sourceDeclared, res.Source)
	assert.Equal(t, "plex-0", res.Leader)
	assert.Equal(t, []string{"Audio Books"}, res.Undeclared, "kept, never deleted")
	require.Len(t, res.Libraries, 2)
	assert.Equal(t, libraryResult{Name: "Movies", SectionKey: "3", Agent: "tv.plex.agents.movie", Locations: []string{"/media/movies"}, Drifted: true}, res.Libraries[0])
	assert.Equal(t, "TV Shows", res.Libraries[1].Name)
	assert.Equal(t, []string{"/media/tv"}, res.Libraries[1].Locations, "clustarr's folder, mapped")
	assert.Len(t, res.Providers, 2)
	assert.Equal(t, providerRegistered, res.Providers[1].State)
	assert.Equal(t, "Cluster Plex", f.pref("FriendlyName"), "the lease holder holds its own Plex at once")
	assert.Equal(t, "0", f.pref("logDebug"))
	assert.Equal(t, "Cluster Plex", m.enforcedPreferences("")["FriendlyName"], "the declaration replaces the values at the next start")
	assert.Equal(t, []string{"Movies", "TV Shows"}, m.provision().LibraryNames())

	before := len(f.writes)
	again := decode(t, call(m, http.MethodPut, ConfigPath, declaration(roots)))
	assert.Equal(t, res, again)
	assert.Len(t, f.writes, before, "the same declaration is answered from the last apply")

	// A preference no longer declared returns to Plex's default.
	f.mu.Lock()
	f.prefs["logDebug"] = plexapi.ServerPref{Value: "1", Default: "0"}
	f.mu.Unlock()
	fewer := strings.Replace(declaration(roots), `"hash":"h1"`, `"hash":"h2"`, 1)
	fewer = strings.Replace(fewer, `,{"name":"logDebug","value":"0"}`, "", 1)
	decode(t, call(m, http.MethodPut, ConfigPath, fewer))
	require.NoError(t, m.syncDeclaredPrefs(t.Context()))
	assert.Equal(t, "0", f.pref("logDebug"))

	rel := decode(t, call(m, http.MethodPut, ConfigPath, `{"hash":"","release":true,"preferences":[],"providers":[],"libraries":[]}`))
	assert.Equal(t, sourceValues, rel.Source)
	assert.Equal(t, "From Values", m.enforcedPreferences("")["FriendlyName"], "the values apply again")
	assert.Empty(t, m.provision().LibraryNames())
	f.mu.Lock()
	assert.Len(t, f.sections, 3, "a release deletes nothing from Plex")
	f.mu.Unlock()
}

func TestADeclarationThatCannotApplyIsRefusedWhole(t *testing.T) {
	m, roots := declaredManager(t, &declaredPMS{prefs: map[string]plexapi.ServerPref{}})
	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"forced preference": {strings.Replace(declaration(roots), `"name":"logDebug"`, `"name":"RelayEnabled"`, 1), http.StatusBadRequest},
		"unmapped folder":   {strings.Replace(declaration(roots), "/data/media/tv", "/elsewhere/tv", 1), http.StatusUnprocessableEntity},
		"not json":          {"{", http.StatusBadRequest},
		"release with more": {`{"release":true,"preferences":[{"name":"FriendlyName","value":"x"}]}`, http.StatusBadRequest},
	} {
		rr := call(m, http.MethodPut, ConfigPath, tc.body)
		assert.Equal(t, tc.code, rr.Code, "%s: %s", name, rr.Body.String())
	}
	_, ok := m.storedDeclaration()
	assert.False(t, ok, "nothing kept")
}

func TestARefusedProviderIsReportedAndTheRestApplied(t *testing.T) {
	f := &declaredPMS{prefs: map[string]plexapi.ServerPref{}}
	m, roots := declaredManager(t, f)
	f.refuse = map[string]bool{roots + "/plex/tv": true}
	res := decode(t, call(m, http.MethodPut, ConfigPath, declaration(roots)))
	assert.Equal(t, providerRefused, res.Providers[1].State)
	assert.Contains(t, res.Providers[1].Message, "unsupported metadata types")
	assert.NotEmpty(t, res.Libraries[0].SectionKey, "Movies made")
	assert.NotEmpty(t, res.Libraries[1].Error, "TV Shows held back")
}
