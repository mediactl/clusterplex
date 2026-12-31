package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
	plexsearch "github.com/mediactl/clusterplex/pkg/plex/search"
)

// plex.discoverSearch.mode is off unless set: a chart that does not know
// the key runs nothing new. Its accounts are the managed ones unless set,
// and a value that is no mode, or no set of accounts, is refused.
func TestDiscoverSearchIsOffAndForManagedAccountsUnlessSet(t *testing.T) {
	load := func(section map[string]any) (DiscoverSearchConfig, error) {
		v := viper.New()
		if section != nil {
			v.Set(discoverSearchKey, section)
		}
		return loadDiscoverSearch(v)
	}
	for _, tc := range []struct {
		name    string
		section map[string]any
		want    DiscoverSearchConfig
	}{
		{"unset", nil, DiscoverSearchConfig{Mode: discoverSearchOff, Accounts: discoverSearchManaged}},
		{"empty", map[string]any{"mode": ""}, DiscoverSearchConfig{Mode: discoverSearchOff, Accounts: discoverSearchManaged}},
		{"off", map[string]any{"mode": "off"}, DiscoverSearchConfig{Mode: discoverSearchOff, Accounts: discoverSearchManaged}},
		{"observe", map[string]any{"mode": "observe"}, DiscoverSearchConfig{Mode: discoverSearchObserve, Accounts: discoverSearchManaged}},
		{"add", map[string]any{"mode": "add"}, DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchManaged}},
		{
			"add for everyone",
			map[string]any{"mode": "add", "accounts": "everyone"},
			DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchEveryone},
		},
		{
			// Chart 0.6.17 wrote the key, for a switch that is no more.
			"add, with a key this manager does not know",
			map[string]any{"mode": "add", "restrictionprofiles": true},
			DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchManaged},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds, err := load(tc.section)
			require.NoError(t, err)
			assert.Equal(t, tc.want, ds)
		})
	}
	_, err := load(map[string]any{"mode": "on"})
	assert.Error(t, err)
	_, err = load(map[string]any{"mode": "add", "accounts": "friends"})
	assert.Error(t, err)

	// A trial is read with the section, and a step that is none refuses it.
	on, err := load(map[string]any{"mode": "add", "trial": map[string]any{"accounts": []any{11, 12}, "shape": []any{"-source", "image"}}})
	require.NoError(t, err)
	assert.Equal(t, DiscoverSearchTrial{Accounts: []int64{11, 12}, Shape: []string{"-source", "image"}}, on.Trial)
	_, err = load(map[string]any{"mode": "add", "trial": map[string]any{"accounts": []any{11}, "shape": []any{"source"}}})
	assert.ErrorContains(t, err, "trial.shape")
	on, err = load(map[string]any{"mode": "add", "trial": map[string]any{"accounts": []any{11}, "page": []any{"-slug", "@librarySectionID=0"}}})
	require.NoError(t, err)
	assert.Equal(t, DiscoverSearchTrial{Accounts: []int64{11}, Page: []string{"-slug", "@librarySectionID=0"}}, on.Trial)
	_, err = load(map[string]any{"mode": "add", "trial": map[string]any{"accounts": []any{11}, "page": []any{"@librarySectionID"}}})
	assert.ErrorContains(t, err, "trial.page")
}

// The settings follow the config file while the manager runs, as the chart
// writes it: a change is what the next search meets, with no restart. A
// file that stops reading, or states a mode that is none, keeps the last
// settings.
func TestTheSearchSettingsFollowTheConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	write := func(body string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		// A file written twice within the clock's grain is told apart
		// by its size here; the kubelet's swap changes the link too.
		require.NoError(t, os.Chtimes(path, time.Now(), time.Now().Add(time.Duration(len(body))*time.Second)))
	}
	write("plex:\n  discoverSearch:\n    mode: \"add\"\n    accounts: \"managed\"\n")
	v := viper.New()
	v.SetConfigFile(path)
	require.NoError(t, v.ReadInConfig())
	start, err := loadDiscoverSearch(v)
	require.NoError(t, err)
	s := &searchSettings{path: path, log: slog.New(slog.DiscardHandler), cur: start}
	require.Equal(t, DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchManaged}, s.current())

	write("plex:\n  discoverSearch:\n    mode: \"add\"\n    accounts: \"everyone\"\n")
	assert.Equal(t, DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchEveryone}, s.current())

	// A trial is written into the file by hand, and is met as any other
	// change is; one whose steps do not read keeps the last.
	trial := DiscoverSearchTrial{Accounts: []int64{11}, Shape: []string{"-source", "+librarySectionID=0", "image"}}
	write("plex:\n  discoverSearch:\n    mode: \"add\"\n    accounts: \"everyone\"\n    trial:\n      accounts: [11]\n      shape:\n        - \"-source\"\n        - \"+librarySectionID=0\"\n        - image\n")
	assert.Equal(t, DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchEveryone, Trial: trial}, s.current())
	write("plex:\n  discoverSearch:\n    mode: \"add\"\n    accounts: \"everyone\"\n    trial:\n      accounts: [11]\n      shape: [\"-source\", \"imagine\"]\n")
	assert.Equal(t, trial, s.current().Trial, "a step that is none keeps the last trial")
	write("plex:\n  discoverSearch:\n    mode: \"add\"\n    accounts: \"everyone\"\n    trial:\n      accounts: [11]\n      shape: [\"-slug\"]\n")
	assert.Equal(t, DiscoverSearchTrial{Accounts: []int64{11}, Shape: []string{"-slug"}}, s.current().Trial, "a round of the trial is an edit of the file")
	write("plex:\n  discoverSearch:\n    mode: \"add\"\n    accounts: \"everyone\"\n")
	assert.Equal(t, DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchEveryone}, s.current(), "and its end the section as the chart writes it")

	write("plex:\n  discoverSearch:\n    mode: \"sideways\"\n")
	assert.Equal(t, discoverSearchAdd, s.current().Mode, "a mode that is none keeps the last settings")
	write("plex: [not, a, map\n")
	assert.Equal(t, discoverSearchAdd, s.current().Mode, "and so does a file that does not parse")
	require.NoError(t, os.Remove(path))
	assert.Equal(t, discoverSearchEveryone, s.current().Accounts, "and one that is gone")

	write("plex:\n  discoverSearch:\n    mode: \"off\"\n")
	assert.Equal(t, DiscoverSearchConfig{Mode: discoverSearchOff, Accounts: discoverSearchManaged}, s.current(), "off is the switch that needs no restart")
	write("logging:\n  level: info\n")
	assert.Equal(t, discoverSearchOff, s.current().Mode, "a file without the section is off")

	// With no file the settings are the ones the manager started with.
	none := &searchSettings{log: slog.New(slog.DiscardHandler), cur: start}
	assert.Equal(t, start, none.current())
}

// What the settings have a search do: titles are added in add alone, and
// not by a deployment kept away from Plex's own services; every account
// plex.tv lists gains them under everyone alone. The Live TV guide's rows
// go with add.
func TestTheSettingsAreTheRuleOfASearch(t *testing.T) {
	trialShape, err := plexsearch.ParseShape([]string{"-source", "image"})
	require.NoError(t, err)
	trialPage, err := plexsearch.ParseShape([]string{"-slug", "@librarySectionID=0"})
	require.NoError(t, err)
	for _, tc := range []struct {
		name    string
		cfg     DiscoverSearchConfig
		blocked bool
		want    plexsearch.Rule
	}{
		{"off", DiscoverSearchConfig{Mode: discoverSearchOff, Accounts: discoverSearchManaged}, false, plexsearch.Rule{}},
		{"observe", DiscoverSearchConfig{Mode: discoverSearchObserve, Accounts: discoverSearchManaged}, false, plexsearch.Rule{}},
		{"add", DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchManaged}, false, plexsearch.Rule{Add: true, Guide: true}},
		{"add for everyone", DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchEveryone}, false, plexsearch.Rule{Add: true, Everyone: true, Guide: true}},
		{"add, kept away from Plex's services", DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchEveryone}, true, plexsearch.Rule{Everyone: true}},
		{"observe for everyone", DiscoverSearchConfig{Mode: discoverSearchObserve, Accounts: discoverSearchEveryone}, false, plexsearch.Rule{Everyone: true}},
		{
			"add, with a trial",
			DiscoverSearchConfig{Mode: discoverSearchAdd, Accounts: discoverSearchManaged, Trial: DiscoverSearchTrial{Accounts: []int64{11}, Shape: []string{"-source", "image"}, Page: []string{"-slug", "@librarySectionID=0"}}},
			false,
			plexsearch.Rule{Add: true, Guide: true, Trial: plexsearch.Trial{Accounts: []int64{11}, Shape: trialShape, Page: trialPage}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.cfg.rule(tc.blocked))
		})
	}
}

// The diverter by mode. off watches nothing. observe counts a search and
// leaves it to Plex. add leaves the owner's search to Plex, told by the
// token in Preferences.xml, and a search whose account is not known too:
// the accounts are the managed ones unless set, and a pod that cannot read
// plex.tv's lists knows no one. A deployment kept away from Plex's own
// services observes in add. No case here reaches the cloud.
func TestSearchDiverterByMode(t *testing.T) {
	const search = "/library/search?query=dune&searchTypes=movies,tv&includeExternalMedia=1"
	for _, tc := range []struct {
		name, mode, token string
		block             bool
		result            string
	}{
		{name: "off", mode: discoverSearchOff},
		{name: "observe", mode: discoverSearchObserve, token: "a-members-token", result: "observed"},
		{name: "add, the owner's search", mode: discoverSearchAdd, token: "server-token", result: "owner"},
		{name: "add, an account nobody knows", mode: discoverSearchAdd, token: "a-members-token", result: "unknown"},
		{name: "add, kept away from Plex's services", mode: discoverSearchAdd, token: "a-members-token", block: true, result: "observed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{Logger: slog.New(slog.DiscardHandler)}
			m.Config.PlexDir = t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(m.Config.PlexDir, "Preferences.xml"),
				[]byte(`<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<Preferences MachineIdentifier="x" PlexOnlineToken="server-token"/>`), 0o600))
			m.Config.DiscoverSearch = DiscoverSearchConfig{Mode: tc.mode, Accounts: discoverSearchManaged}
			m.Config.BlockPlexTV = tc.block
			reg := prometheus.NewRegistry()
			divert := m.searchDiverterWith(t.Context(), "127.0.0.1:1", reg, "http://127.0.0.1:1")
			if tc.result == "" {
				require.Nil(t, divert)
				return
			}
			require.NotNil(t, divert)
			req := httptest.NewRequest(http.MethodGet, search, nil)
			req.Header.Set("Accept", "application/json")
			req.Header.Set("X-Plex-Token", tc.token)
			req.Header.Set("X-Plex-Platform", "tvOS")
			resp, claimed := divert(t.Context(), req)
			assert.False(t, claimed)
			assert.Nil(t, resp)

			families, err := reg.Gather()
			require.NoError(t, err)
			var results []string
			for _, f := range families {
				if f.GetName() != "clusterplex_search_requests_total" {
					continue
				}
				for _, metric := range f.GetMetric() {
					for _, l := range metric.GetLabel() {
						if l.GetName() == "result" {
							results = append(results, l.GetValue())
						}
					}
				}
			}
			assert.Equal(t, []string{tc.result}, results)
		})
	}
}

// The accounts are read through the manager's own plex.tv relay, as the
// diverter reads them: the two lists are on the relay's routes, asked of
// plex.tv with the server's own token by the lease holder, and a token
// plex.tv lists for a managed member of the Home is that member's, with
// what its share's filters let it be shown.
func TestTheAccountsAreReadThroughThePlexTVRelay(t *testing.T) {
	var asked []string
	tv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path+" token="+r.Header.Get("X-Plex-Token")+" client="+r.Header.Get("X-Plex-Client-Identifier"))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/api/v2/server/access_tokens":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"type": "device", "token": "an-owners-device", "owned": true, "tokenDisabled": false},
				{
					"type": "server", "token": "a-managed-members", "owned": false, "invited": map[string]any{"id": 11},
					"settings": map[string]any{"filterAll": nil, "filterMovies": "contentRating=G%2CTV-G", "filterTelevision": "label!=A+label"},
				},
			})
		case "/api/v2/home/users":
			_ = json.NewEncoder(w).Encode(map[string]any{"users": []map[string]any{{"id": 11, "restricted": true, "restrictionProfile": nil}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tv.Close()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Preferences.xml"), []byte(claimedPrefs), 0o600))
	m := &Manager{Config: Config{PlexDir: dir}, Logger: slog.New(slog.DiscardHandler), plexTVURL: tv.URL}
	m.stopLeader = func() {}
	mux := http.NewServeMux()
	m.registerPlexTV(mux)
	relay := httptest.NewServer(mux)
	defer relay.Close()

	accounts := &plexaccounts.Directory{URL: relay.URL + PlexTVPrefix, Token: m.onlineToken, Logger: slog.New(slog.DiscardHandler)}
	n, err := accounts.Refresh(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	a, known := accounts.Lookup("a-managed-members")
	require.True(t, known)
	assert.Equal(t, plexaccounts.Account{ID: 11, Managed: true, Movies: plexaccounts.Limits{{AllowRatings: []string{"G", "TV-G"}}}}, a)
	a, known = accounts.Lookup("an-owners-device")
	require.True(t, known)
	assert.True(t, a.Owner)
	assert.Equal(t, []string{
		"GET /api/v2/server/access_tokens token=server-token client=mach1",
		"GET /api/v2/home/users token=server-token client=mach1",
	}, asked)
}
