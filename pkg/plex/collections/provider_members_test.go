package collections_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plex/collections"
)

// fakeMembersProvider answers clustarr's members route: the movies root
// its Movies by name, the tv root its Series.
func fakeMembersProvider(t *testing.T) *httptest.Server {
	t.Helper()
	movies := map[string]string{"dune-2021": "plex://movie/5d776be17a53e9001e732ab9"}
	shows := map[string]string{"severance": "plex://show/5eb6b5ffac1f29003f4a737b", "dune-2021": "plex://show/000000000000000000000001"}
	answer := func(w http.ResponseWriter, r *http.Request, typ string, have map[string]string) {
		var md []map[string]string
		for _, n := range r.URL.Query()["name"] {
			if g, ok := have[n]; ok {
				md = append(md, map[string]string{"name": n, "type": typ, "guid": g})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"size": len(md), "Metadata": md}})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /plex/movies/library/members", func(w http.ResponseWriter, r *http.Request) { answer(w, r, "movie", movies) })
	mux.HandleFunc("GET /plex/tv/library/members", func(w http.ResponseWriter, r *http.Request) { answer(w, r, "show", shows) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestProviderMembersResolvesEachMemberByItsRootsAnswer(t *testing.T) {
	srv := fakeMembersProvider(t)
	r := collections.ProviderMembers{ProviderCatalog: collections.ProviderCatalog{
		// The old root has no members route: it answers none, not an error.
		Providers: []string{srv.URL + "/plex/old", srv.URL + "/plex/movies", srv.URL + "/plex/tv/"},
	}}
	movie := collections.Member{Kind: "Movie", Name: "dune-2021"}
	show := collections.Member{Kind: "Series", Name: "severance"}
	missing := collections.Member{Kind: "Movie", Name: "not-in-clustarr"}
	got, err := r.GUIDs(t.Context(), "clustarr-system", []collections.Member{movie, show, missing})
	require.NoError(t, err)
	assert.Equal(t, map[collections.Member]string{
		movie: "plex://movie/5d776be17a53e9001e732ab9",
		show:  "plex://show/5eb6b5ffac1f29003f4a737b",
	}, got, "a Movie takes the movies root's answer, never a Series of its name")
}

func TestProviderMembersFailsOnAProviderThatFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	r := collections.ProviderMembers{ProviderCatalog: collections.ProviderCatalog{Providers: []string{srv.URL + "/plex/movies"}}}
	_, err := r.GUIDs(t.Context(), "ns", []collections.Member{{Kind: "Movie", Name: "x"}})
	require.Error(t, err, "no partial answer")
}
