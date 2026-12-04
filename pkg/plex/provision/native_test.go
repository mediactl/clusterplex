package provision_test

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
	plexprovision "github.com/mediactl/clusterplex/pkg/plex/provision"
)

// nfoMusic is Plex's own NFO music agent group as talos lists it
// (2026-12-03): built in, never registered or created by anyone.
var nfoMusic = plexapi.Group{ID: 9, Title: "Plex NFO Music", PrimaryIdentifier: "tv.plex.agents.nfo.music"}

func withMusic(cfg plexprovision.Config) plexprovision.Config {
	cfg.Libraries = append(cfg.Libraries, plexprovision.Library{
		Name: "Music", Type: "artist", Provider: nfoMusic.PrimaryIdentifier, Language: "en-US",
		Locations: []string{"/media/music"}, Native: true,
	})
	return cfg
}

// A music library is native (clustarr's 2026-12-03 parity audit): PMS
// takes a custom provider for movies and shows alone, so clustarr's music
// reaches Plex as files and NFOs, matched by Plex's NFO agent. The section
// is created as Plex Web creates one -- type 8, the Plex Music scanner,
// the agent's own group -- with no provider registered and no group
// created for it; and nothing of it is the projection's: its key is not
// reported, and Plex keeps its analysis settings.
func TestANativeMusicLibraryIsCreatedOnPlexsOwnAgentAndOwnedByNoProjection(t *testing.T) {
	pms := &fakePMS{groups: []plexapi.Group{nfoMusic}}
	p := &plexprovision.Provisioner{Logger: slog.New(slog.DiscardHandler), PMS: pms.server(t), Config: withMusic(config(roots(t, nil), false))}

	res, err := p.Run(t.Context())
	require.NoError(t, err)
	assert.Equal(t, plexprovision.Converged, res)
	require.Len(t, pms.created, 3)
	music := pms.created[2]
	assert.Equal(t, "Music", music.Get("name"))
	assert.Equal(t, "8", music.Get("type"))
	assert.Equal(t, "Plex Music", music.Get("scanner"))
	assert.Equal(t, "tv.plex.agents.nfo.music", music.Get("agent"))
	assert.Equal(t, "9", music.Get("metadataAgentProviderGroupId"))
	assert.Equal(t, []string{"/media/music"}, music["locations"])

	writes := pms.Writes()
	assert.Equal(t, 2, count(writes, "POST /media/providers/metadata"), "only the two custom providers are registered")
	assert.Equal(t, 2, count(writes, "POST /media/providers/metadata/group"), "a built-in agent's group is never created")
	assert.False(t, slices.ContainsFunc(writes, func(w string) bool { return len(w) > 26 && w[:26] == "PUT /library/sections/3/pr" }),
		"the music library's analysis settings are Plex's: %v", writes)
	assert.Equal(t, "true", pms.prefs["3"]["enableLoudnessAnalysis"])
	assert.Equal(t, map[string]string{"Movies": "1", "TV": "2"}, p.Keys(), "the projection owns no native section")

	before := len(writes)
	_, err = p.Run(t.Context())
	require.NoError(t, err)
	assert.Len(t, pms.Writes(), before, "a second run against a converged server writes nothing")
}

// A native library whose agent Plex does not list is an error run, and the
// other libraries are provisioned all the same.
func TestANativeLibraryOnAnAgentPlexLacksIsAnError(t *testing.T) {
	pms := &fakePMS{}
	p := &plexprovision.Provisioner{Logger: slog.New(slog.DiscardHandler), PMS: pms.server(t), Config: withMusic(config(roots(t, nil), false))}

	res, err := p.Run(t.Context())
	require.ErrorContains(t, err, `Plex has no agent "tv.plex.agents.nfo.music"`)
	assert.Equal(t, plexprovision.Errored, res)
	assert.Len(t, pms.created, 2, "the movie and show libraries are created")
}

// A native music library on a section that exists under another agent is
// drift, reported and left alone, as for any library.
func TestANativeLibraryOnAnotherAgentIsDrift(t *testing.T) {
	pms := &fakePMS{
		groups:   []plexapi.Group{nfoMusic},
		sections: []plexapi.Section{{Key: "7", Type: "artist", Title: "Music", Agent: "tv.plex.agents.music", Location: []plexapi.Location{{Path: "/media/music"}}}},
		prefs:    map[string]map[string]string{"7": newSectionPrefs("artist")},
	}
	drifted := map[string]bool{}
	cfg := withMusic(config(roots(t, nil), false))
	p := &plexprovision.Provisioner{
		Logger: slog.New(slog.DiscardHandler), PMS: pms.server(t), Config: cfg,
		Drift: func(lib string, d bool) { drifted[lib] = d },
	}

	_, err := p.Run(t.Context())
	require.NoError(t, err)
	assert.True(t, drifted["Music"])
	assert.Equal(t, "tv.plex.agents.music", pms.sections[0].Agent)
}

func TestValidateANativeLibrary(t *testing.T) {
	native := plexprovision.Library{
		Name: "Music", Type: "artist", Provider: "tv.plex.agents.nfo.music", Locations: []string{"/media/music"}, Native: true,
	}
	for name, tc := range map[string]struct {
		mutate func(*plexprovision.Library)
		ok     bool
	}{
		"an artist library on the NFO agent": {mutate: func(*plexprovision.Library) {}, ok: true},
		"a native show library":              {mutate: func(l *plexprovision.Library) { l.Type = "show" }, ok: true},
		"its own analysis settings": {mutate: func(l *plexprovision.Library) {
			l.Preferences = []plexprovision.Preference{{Name: "enableLoudnessAnalysis", Value: "1"}}
		}, ok: true},
		"an artist library not native":   {mutate: func(l *plexprovision.Library) { l.Native = false }},
		"a custom provider":              {mutate: func(l *plexprovision.Library) { l.Provider = "tv.plex.agents.custom.clustarr.music" }},
		"a provider not an agent":        {mutate: func(l *plexprovision.Library) { l.Provider = "com.example.music" }},
		"a type Plex has no scanner for": {mutate: func(l *plexprovision.Library) { l.Type = "photo" }},
	} {
		t.Run(name, func(t *testing.T) {
			l := native
			tc.mutate(&l)
			err := plexprovision.Config{Libraries: []plexprovision.Library{l}}.Validate()
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// A native library is not one the seeder writes into, the scan route
// diverts or the projection's provider lookup answers with.
func TestANativeLibraryIsNoProjectedLibrary(t *testing.T) {
	cfg := plexprovision.Config{Libraries: []plexprovision.Library{
		{Name: "Plex Movies", Type: "movie", Provider: "tv.plex.agents.nfo.movie", Native: true},
		{Name: "Movies", Type: "movie", Provider: "tv.plex.agents.custom.clustarr.movies", FormerNames: []string{"Films"}},
		{Name: "Music", Type: "artist", Provider: "tv.plex.agents.nfo.music", FormerNames: []string{"Songs"}, Native: true},
	}}
	assert.Equal(t, []string{"Movies"}, cfg.LibraryNames())
	assert.Equal(t, []string{"Movies", "Films"}, cfg.LibraryTitles())
	assert.Equal(t, "tv.plex.agents.custom.clustarr.movies", cfg.ProviderFor("movie"))
	assert.Empty(t, cfg.ProviderFor("artist"))
}

func count(ss []string, s string) int {
	n := 0
	for _, x := range ss {
		if x == s {
			n++
		}
	}
	return n
}
