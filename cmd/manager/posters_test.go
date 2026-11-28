package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plexposters"
)

// plex.compactPosters.mode is off unless set: a chart that does not know
// the key runs nothing new. observe has the proxy count poster requests;
// serve is not built yet and watches as observe does rather than refuse to
// start, since a manager that does not start is a Plex that does not.
func TestCompactPostersModeIsOffUnlessSet(t *testing.T) {
	load := func(section map[string]any) (CompactPostersConfig, error) {
		v := viper.New()
		if section != nil {
			v.Set(compactPostersKey, section)
		}
		return loadCompactPosters(v)
	}
	for _, tc := range []struct {
		name     string
		section  map[string]any
		observes bool
	}{
		{"unset", nil, false},
		{"empty", map[string]any{"mode": ""}, false},
		{"off", map[string]any{"mode": "off"}, false},
		{"observe", map[string]any{"mode": "observe"}, true},
		{"serve", map[string]any{"mode": "serve", "rules": []any{map[string]any{"maxWidth": 450}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp, err := load(tc.section)
			require.NoError(t, err)
			assert.Equal(t, tc.observes, cp.Observes())
		})
	}
	_, err := load(map[string]any{"mode": "on"})
	assert.Error(t, err)
}

// serve needs a rule to say which requests are small, and a rule is a
// positive width; observe takes rules and does nothing with them.
func TestCompactPostersRules(t *testing.T) {
	load := func(section map[string]any) (CompactPostersConfig, error) {
		v := viper.New()
		v.Set(compactPostersKey, section)
		return loadCompactPosters(v)
	}
	rule := func(w any) []any { return []any{map[string]any{"maxWidth": w}} }

	cp, err := load(map[string]any{"mode": "serve", "rules": rule(450)})
	require.NoError(t, err)
	assert.Equal(t, []plexposters.Rule{{MaxWidth: 450}}, cp.Rules)

	// serve with no rule loads: a hand-edited ConfigMap that forgot its
	// rules must not stop the manager, and so Plex, from starting. The
	// diverter then observes (TestPostersDiverterByMode).
	cp, err = load(map[string]any{"mode": "serve"})
	require.NoError(t, err)
	assert.Empty(t, cp.Rules)

	for _, w := range []any{0, -1} {
		_, err = load(map[string]any{"mode": "serve", "rules": rule(w)})
		require.ErrorContains(t, err, "maxWidth")
	}

	cp, err = load(map[string]any{"mode": "observe", "rules": rule(450)})
	require.NoError(t, err)
	assert.Len(t, cp.Rules, 1)
}

// The diverter by mode, on a Manager with no database pool: off watches
// nothing; observe and serve claim nothing they cannot answer, and a
// poster request on a manager without a pool is left to Plex, not a panic
// (the manager's death is Plex's).
func TestPostersDiverterByMode(t *testing.T) {
	const grid = "/photo/:/transcode?width=360&height=360&minSize=1&format=jpeg&url=%2Flibrary%2Fmetadata%2F1%2Fthumb%2F5"
	lists := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"posters":[]}`)
	}))
	defer lists.Close()
	rules := []plexposters.Rule{{MaxWidth: 450}}
	for _, tc := range []struct {
		name    string
		cp      CompactPostersConfig
		uiURL   string
		watches bool
	}{
		{"off", CompactPostersConfig{Mode: compactPostersOff}, lists.URL, false},
		{"observe", CompactPostersConfig{Mode: compactPostersObserve}, lists.URL, true},
		{"observe without clustarr's UI", CompactPostersConfig{Mode: compactPostersObserve}, "", true},
		{"serve", CompactPostersConfig{Mode: compactPostersServe, Rules: rules}, lists.URL, true},
		{"serve without clustarr's UI observes", CompactPostersConfig{Mode: compactPostersServe, Rules: rules}, "", true},
		{"serve without a rule observes", CompactPostersConfig{Mode: compactPostersServe}, lists.URL, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{Logger: slog.New(slog.DiscardHandler)}
			m.Config.CompactPosters = tc.cp
			m.Config.Clustarr.UIURL = tc.uiURL
			divert := m.postersDiverterWith(t.Context(), "127.0.0.1:1", prometheus.NewRegistry())
			if !tc.watches {
				require.Nil(t, divert)
				return
			}
			require.NotNil(t, divert)
			req := httptest.NewRequest(http.MethodGet, grid, nil)
			req.Header.Set("X-Plex-Token", "t")
			resp, claimed := divert(t.Context(), req)
			assert.False(t, claimed)
			assert.Nil(t, resp)
			// The observer's own loop reads the row too.
			time.Sleep(50 * time.Millisecond)
		})
	}
}
