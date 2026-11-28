package main

import (
	"testing"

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

	_, err = load(map[string]any{"mode": "serve"})
	require.ErrorContains(t, err, "plex.compactPosters.rules")

	for _, w := range []any{0, -1} {
		_, err = load(map[string]any{"mode": "serve", "rules": rule(w)})
		require.ErrorContains(t, err, "maxWidth")
	}

	cp, err = load(map[string]any{"mode": "observe", "rules": rule(450)})
	require.NoError(t, err)
	assert.Len(t, cp.Rules, 1)
}
