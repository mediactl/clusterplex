package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plex.discoverSearch.mode is off unless set: a chart that does not know
// the key runs nothing new, and a value that is no mode is refused.
func TestDiscoverSearchModeIsOffUnlessSet(t *testing.T) {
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
		want    string
	}{
		{"unset", nil, discoverSearchOff},
		{"empty", map[string]any{"mode": ""}, discoverSearchOff},
		{"off", map[string]any{"mode": "off"}, discoverSearchOff},
		{"observe", map[string]any{"mode": "observe"}, discoverSearchObserve},
		{"add", map[string]any{"mode": "add"}, discoverSearchAdd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds, err := load(tc.section)
			require.NoError(t, err)
			assert.Equal(t, tc.want, ds.Mode)
		})
	}
	_, err := load(map[string]any{"mode": "on"})
	assert.Error(t, err)
}

// The diverter by mode. off watches nothing. observe counts a search and
// leaves it to Plex. add leaves the owner's search to Plex, told by the
// token in Preferences.xml; and a deployment kept away from Plex's own
// services observes in add too, a member's search included: the cloud is
// asked nothing. No case here reaches the cloud.
func TestSearchDiverterByMode(t *testing.T) {
	const search = "/library/search?query=dune&searchTypes=movies,tv"
	for _, tc := range []struct {
		name, mode, token string
		block             bool
		result            string
	}{
		{name: "off", mode: discoverSearchOff},
		{name: "observe", mode: discoverSearchObserve, token: "a-members-token", result: "observed"},
		{name: "add, the owner's search", mode: discoverSearchAdd, token: "server-token", result: "owner"},
		{name: "add, kept away from Plex's services", mode: discoverSearchAdd, token: "a-members-token", block: true, result: "observed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{Logger: slog.New(slog.DiscardHandler)}
			m.Config.PlexDir = t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(m.Config.PlexDir, "Preferences.xml"),
				[]byte(`<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<Preferences MachineIdentifier="x" PlexOnlineToken="server-token"/>`), 0o600))
			m.Config.DiscoverSearch.Mode = tc.mode
			m.Config.BlockPlexTV = tc.block
			reg := prometheus.NewRegistry()
			divert := m.searchDiverterWith("127.0.0.1:1", reg)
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
