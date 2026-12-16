package declared_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	"github.com/mediactl/clusterplex/pkg/plex/declared"
)

// talos maps clustarr's /data/media to Plex's /media.
var talos = clustarrwatch.NewMapper([]clustarrwatch.Mapping{{Clustarr: "/data/media", Plex: "/media"}})

// movies is talos' Movies library as clustarr declares it.
func movies() declared.Declaration {
	return declared.Declaration{
		Preferences: []declared.Preference{{Name: "FriendlyName", Value: "Cluster Plex"}},
		Providers:   []declared.Provider{{URI: "http://clustarr-ui.clustarr-system.svc.cluster.local:8080/plex/movies"}},
		Libraries: []declared.Library{{
			Name: "Movies", FormerNames: []string{"Clustarr Movies"}, Type: "movie",
			Provider: "tv.plex.agents.custom.clustarr.movies", Language: "en-US",
			Locations: []string{"/data/media/movies"},
		}},
	}
}

func TestADeclarationIsProvisionedOnPlexsPaths(t *testing.T) {
	cfg, err := movies().Provision(talos)
	require.NoError(t, err)
	require.Len(t, cfg.Libraries, 1)
	assert.Equal(t, []string{"/media/movies"}, cfg.Libraries[0].Locations)
	assert.Equal(t, []string{"Clustarr Movies"}, cfg.Libraries[0].FormerNames)
	require.Len(t, cfg.Providers, 1)
	assert.Equal(t, movies().Providers[0].URI, cfg.Providers[0].URI)
	require.NoError(t, movies().Validate(talos))
}

func TestWhatCannotApplyIsInvalidWhole(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*declared.Declaration)
		is     error
	}{
		"a folder no mapping covers": {
			change: func(d *declared.Declaration) { d.Libraries[0].Locations = []string{"/srv/movies"} },
			is:     declared.ErrUnmapped,
		},
		"a preference declared twice": {
			change: func(d *declared.Declaration) {
				d.Preferences = append(d.Preferences, declared.Preference{Name: "FriendlyName", Value: "Other"})
			},
		},
		"a preference cluster-plex forces": {
			change: func(d *declared.Declaration) {
				d.Preferences = append(d.Preferences, declared.Preference{Name: "customConnections", Value: "https://x"})
			},
		},
		"a library declared twice": {
			change: func(d *declared.Declaration) { d.Libraries = append(d.Libraries, d.Libraries[0]) },
		},
		"a provider that is no URL": {
			change: func(d *declared.Declaration) { d.Providers[0].URI = "clustarr-ui/plex/movies" },
		},
		"a release that declares something": {
			change: func(d *declared.Declaration) { d.Release = true },
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := movies()
			tc.change(&d)
			err := d.Validate(talos)
			require.ErrorIs(t, err, declared.ErrInvalid)
			if tc.is != nil {
				assert.ErrorIs(t, err, tc.is)
			}
		})
	}
	assert.NoError(t, declared.Declaration{Release: true}.Validate(talos), "a bare release is valid")
}

func TestAPreferenceNoLongerDeclaredIsReleasedUntilDeclaredAgain(t *testing.T) {
	store := declared.Store{Path: filepath.Join(t.TempDir(), "cluster-plex", "declaration.json")}

	_, ok, err := store.Load()
	require.NoError(t, err)
	assert.False(t, ok, "nothing is stored before the first save")

	first := movies()
	first.Preferences = append(first.Preferences, declared.Preference{Name: "logDebug", Value: "1"})
	st, err := store.Save(declared.Stored{}, first)
	require.NoError(t, err)
	assert.Empty(t, st.Released)

	st, err = store.Save(st, movies())
	require.NoError(t, err)
	assert.Equal(t, []string{"logDebug"}, st.Released)

	// A save that still leaves it out keeps it released; the pods may not
	// have returned it to the default yet.
	again := movies()
	again.Preferences = nil
	st, err = store.Save(st, again)
	require.NoError(t, err)
	assert.Equal(t, []string{"FriendlyName", "logDebug"}, st.Released)

	st, err = store.Save(st, first)
	require.NoError(t, err)
	assert.Empty(t, st.Released, "a preference declared again is no longer released")

	loaded, ok, err := store.Load()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, st, loaded)

	entries, err := os.ReadDir(filepath.Dir(store.Path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left beside the declaration")

	require.NoError(t, store.Remove())
	_, ok, err = store.Load()
	require.NoError(t, err)
	assert.False(t, ok)
	require.NoError(t, store.Remove(), "removing what is gone is no error")
}

func TestAStoredDeclarationThatIsNotJSONIsAnError(t *testing.T) {
	store := declared.Store{Path: filepath.Join(t.TempDir(), "declaration.json")}
	require.NoError(t, os.WriteFile(store.Path, []byte("{"), 0o600))
	_, _, err := store.Load()
	require.Error(t, err)
}
