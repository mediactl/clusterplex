package provision_test

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
	plexprovision "github.com/mediactl/clusterplex/pkg/plex/provision"
)

// TestAPlanSaysWhatARunWouldDoAndDoesNone: the plan of the live shape --
// Movies on another agent, TV missing, a former name to rename -- is
// read from Plex and writes nothing; a run then does what it said.
func TestAPlanSaysWhatARunWouldDoAndDoesNone(t *testing.T) {
	base := roots(t, nil)
	pms := &fakePMS{
		providers: []plexapi.Provider{{ID: 9, Identifier: "tv.plex.agents.custom.clustarr.movies", URI: base + "/plex/movies"}},
		groups:    []plexapi.Group{{ID: 7, Title: "Clustarr Movies", PrimaryIdentifier: "tv.plex.agents.custom.clustarr.movies"}},
		sections: []plexapi.Section{
			{Key: "3", Type: "movie", Title: "Clustarr Movies", Agent: "tv.plex.agents.movie", Location: []plexapi.Location{{Path: "/media/films"}}},
		},
		prefs: map[string]map[string]string{"3": newSectionPrefs("movie")},
	}
	cfg := config(base, false)
	cfg.Libraries[0].FormerNames = []string{"Clustarr Movies"}
	p := &plexprovision.Provisioner{Logger: slog.New(slog.DiscardHandler), PMS: pms.server(t), Config: cfg}

	plan, err := p.Plan(t.Context())
	require.NoError(t, err)
	assert.Empty(t, pms.Writes(), "a plan writes nothing")
	assert.Equal(t, []string{
		"register metadata provider " + base + "/plex/tv (tv.plex.agents.custom.clustarr.tv)",
		`rename section 3 from "Clustarr Movies" to "Movies"`,
		"section 3's folders are /media/films, declared /media/movies: left as they are",
		"section 3 is on agent tv.plex.agents.movie, declared tv.plex.agents.custom.clustarr.movies: left there (switchAgent is off)",
		"set section 3's settings enableAdMarkerGeneration=0, enableBIFGeneration=0, enableLoudnessAnalysis=0, enableVoiceActivityGeneration=0",
		`create library "TV" (show on tv.plex.agents.custom.clustarr.tv, folders /media/tv)`,
	}, plan)

	_, err = p.Run(t.Context())
	require.NoError(t, err)
	assert.Contains(t, pms.Writes(), "POST /media/providers/metadata")
	assert.Contains(t, pms.Writes(), "POST /library/sections/all")
}

// TestARefusedProviderStopsOnlyItsLibraries: PMS refusing one provider
// (as it refuses the music provider) leaves the other's libraries made,
// and the run's outcome names the refusal and the library it held back.
func TestARefusedProviderStopsOnlyItsLibraries(t *testing.T) {
	base := roots(t, nil)
	pms := &fakePMS{refuse: map[string]bool{base + "/plex/tv": true}}
	p := &plexprovision.Provisioner{Logger: slog.New(slog.DiscardHandler), PMS: pms.server(t), Config: config(base, false)}

	res, err := p.Run(t.Context())
	require.Error(t, err)
	assert.Equal(t, plexprovision.Errored, res)
	out := p.Outcome()
	require.Contains(t, out.Refused, base+"/plex/tv")
	assert.Contains(t, out.Refused[base+"/plex/tv"].Error(), "unsupported metadata types")
	assert.Contains(t, out.Failed, "TV")
	assert.NotContains(t, out.Failed, "Movies")
	assert.Equal(t, map[string]bool{"Movies": false}, out.Drifted)
	keys := p.Keys()
	assert.Contains(t, keys, "Movies", "Movies was made all the same")
}
