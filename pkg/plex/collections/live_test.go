package collections_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plex/api"
	"github.com/mediactl/clusterplex/pkg/plex/collections"
)

// livePMSEnv names a Plex Media Server to run the TMDB collection sync
// against: an unclaimed one with a movie library of at least three
// matched movies, for example the plex-postgresql upgrade rig's stock
// side,
//
//	CLUSTERPLEX_TEST_PMS_URL=http://127.0.0.1:8093
//
// The test makes and deletes one collection there. It reaches
// image.tmdb.org for the poster, as the sync does.
const livePMSEnv = "CLUSTERPLEX_TEST_PMS_URL"

// A TMDB collection made by the sync is one Plex hides items for: what a
// smart collection never does, and the reason the form exists. Against a
// real server, since the hiding is Plex's own bookkeeping.
func TestLiveATMDBCollectionHidesItsMovies(t *testing.T) {
	base := os.Getenv(livePMSEnv)
	if base == "" {
		t.Skipf("%s is not set", livePMSEnv)
	}
	ctx := t.Context()
	pms := &api.Client{BaseURL: base, Token: func() string { return "" }}
	machine, err := pms.Identity(ctx)
	require.NoError(t, err)
	sections, err := pms.Sections(ctx)
	require.NoError(t, err)
	var section api.Section
	for _, s := range sections {
		if s.Type == "movie" {
			section = s
			break
		}
	}
	require.NotEmpty(t, section.Key, "the server has no movie library")
	movies, err := pms.SectionItems(ctx, section.Key, 1)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(movies), 3, "the library needs three movies")

	// The collection holds the first two; clustarr also lists one Plex lacks.
	cat := &catalog{m: map[int64]collections.CatalogCollection{upCollection: {
		Title: "The Up Collection (clustarr test)", Summary: upSummary, Poster: upPosterURL,
		Items: []collections.CatalogItem{
			{GUID: movies[0].GUID, Title: "first"},
			{GUID: movies[1].GUID, Title: "second"},
			{GUID: "plex://movie/000000000000000000000000", Title: "Not In Plex"},
		},
	}}}
	s := &collections.Syncer{PMS: pms, MachineID: machine, Catalog: cat, Fetch: collections.NewImageFetcher(""), Now: time.Now}
	spec := collections.Spec{
		Library: section.Title, ItemType: "movie",
		TMDBCollection: &collections.TMDBCollection{ID: upCollection},
		Settings:       &collections.Settings{Mode: "hideItems"},
	}

	out := s.Sync(ctx, "none", spec, collections.Previous{})
	require.NotEmpty(t, out.RatingKey, out.Message)
	t.Cleanup(func() { _ = pms.DeleteCollection(t.Context(), out.RatingKey) })
	assert.Equal(t, collections.ReasonMembersPending, out.Reason, out.Message)
	assert.Equal(t, []collections.Member{{Kind: "Movie", Name: "Not In Plex"}}, out.Missing)
	assert.Equal(t, 2, out.ItemCount)
	require.NotNil(t, out.Poster, out.Message)
	assert.Equal(t, upPosterURL, out.Poster.URL)

	col, err := pms.Collection(ctx, out.RatingKey)
	require.NoError(t, err)
	assert.False(t, col.Smart, "a normal collection")
	assert.Equal(t, "The Up Collection (clustarr test)", col.Title)
	assert.Equal(t, upSummary, col.Summary)
	prefs, err := pms.CollectionPrefs(ctx, out.RatingKey)
	require.NoError(t, err)
	assert.Equal(t, 1, prefs.Mode, "hide items in this collection")

	// The library's listing, as Plex Web asks for it: the collection in
	// place of its two movies, the third still there.
	listed := func() map[string]string {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/library/sections/"+section.Key+"/all?type=1&includeCollections=1", nil)
		require.NoError(t, err)
		req.Header.Set("Accept", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var page struct {
			MediaContainer struct {
				Metadata []struct {
					RatingKey string `json:"ratingKey"`
					Type      string `json:"type"`
				} `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		got := map[string]string{}
		for _, m := range page.MediaContainer.Metadata {
			got[m.RatingKey] = m.Type
		}
		return got
	}
	got := listed()
	assert.Equal(t, "collection", got[out.RatingKey], "the collection is listed in the library")
	assert.NotContains(t, got, movies[0].RatingKey, "its movies are hidden behind it")
	assert.NotContains(t, got, movies[1].RatingKey)
	assert.Equal(t, "movie", got[movies[2].RatingKey], "a movie outside it is not")

	// A second sync changes nothing and uploads nothing.
	again := s.Sync(ctx, "none", spec, collections.Previous{RatingKey: out.RatingKey, Poster: out.Poster, Background: out.Background})
	assert.Equal(t, collections.ReasonMembersPending, again.Reason, again.Message)
	assert.Empty(t, again.PutBack, again.Message)

	// The movie that left clustarr's list comes back into the library.
	cat.m[upCollection] = collections.CatalogCollection{Title: "The Up Collection (clustarr test)", Items: []collections.CatalogItem{{GUID: movies[0].GUID, Title: "first"}}}
	s.Sync(ctx, "none", spec, collections.Previous{RatingKey: out.RatingKey, Poster: out.Poster})
	got = listed()
	assert.NotContains(t, got, movies[0].RatingKey)
	assert.Equal(t, "movie", got[movies[1].RatingKey], "removed from the collection, shown again")
}

// A normal collection is its title: two of one title in one library are
// two rating keys over one list of members, and Plex refuses to rename a
// collection to a title another holds. That is why one PlexCollection
// holds a title in a library (firstHolder), why find never creates beside
// a collection of the title, and why clustarr's recommender cannot title
// every person's collection alike (owner, 2026-12-30: "Also retitle in
// Plex", then "Check Plex first, then build"). A smart collection is its
// filter, and two of one title stay apart. Against a real server
// (livePMSEnv) with a movie library of four movies; it makes and deletes
// five collections there. Confirmed on PMS 1.43.5.11079, 2026-12-30.
func TestLiveANormalCollectionIsItsTitle(t *testing.T) {
	base := os.Getenv(livePMSEnv)
	if base == "" {
		t.Skipf("%s is not set", livePMSEnv)
	}
	ctx := t.Context()
	pms := &api.Client{BaseURL: base, Token: func() string { return "" }}
	machine, err := pms.Identity(ctx)
	require.NoError(t, err)
	sections, err := pms.Sections(ctx)
	require.NoError(t, err)
	var section api.Section
	var movies []api.Item
	for _, s := range sections {
		if s.Type != "movie" {
			continue
		}
		items, err := pms.SectionItems(ctx, s.Key, 1)
		require.NoError(t, err)
		if len(items) >= 4 {
			section, movies = s, items
			break
		}
	}
	require.NotEmpty(t, section.Key, "the server has no movie library of four movies")

	keysOf := func(of ...api.Item) []string {
		keys := make([]string, len(of))
		for i, m := range of {
			keys[i] = m.RatingKey
		}
		return keys
	}
	collect := func(title, uri string, smart bool) api.Collection {
		c, err := pms.CreateCollection(ctx, section.Key, 1, title, uri, smart)
		require.NoError(t, err)
		t.Cleanup(func() { _ = pms.DeleteCollection(context.WithoutCancel(ctx), c.RatingKey) })
		return c
	}
	members := func(c api.Collection) []string {
		items, err := pms.CollectionChildren(ctx, c.RatingKey)
		require.NoError(t, err)
		return keysOf(items...)
	}

	// Two made under one title: two collections, one list of members.
	const title = "One Title (clustarr test)"
	a := collect(title, collections.ItemsURI(machine, keysOf(movies[0], movies[1])), false)
	b := collect(title, collections.ItemsURI(machine, keysOf(movies[2])), false)
	require.NotEqual(t, a.RatingKey, b.RatingKey)
	both := keysOf(movies[0], movies[1], movies[2])
	assert.ElementsMatch(t, both, members(a), "the first holds the second's member too")
	assert.ElementsMatch(t, both, members(b), "the second holds the first's members too")

	// A third cannot be renamed to the title.
	c := collect("Another Title (clustarr test)", collections.ItemsURI(machine, keysOf(movies[3])), false)
	assert.ErrorIs(t, pms.EditCollection(ctx, section.Key, c.RatingKey, "title", title), api.ErrConflict)
	kept, err := pms.Collection(ctx, c.RatingKey)
	require.NoError(t, err)
	assert.Equal(t, "Another Title (clustarr test)", kept.Title)
	assert.ElementsMatch(t, keysOf(movies[3]), members(c))

	// Two smart collections of one title are two filters.
	const smartTitle = "One Smart Title (clustarr test)"
	first := collect(smartTitle, collections.SmartURI(machine, section.Key, "type=1&guid="+url.QueryEscape(movies[0].GUID)), true)
	second := collect(smartTitle, collections.SmartURI(machine, section.Key, "type=1&guid="+url.QueryEscape(movies[1].GUID)), true)
	require.NotEqual(t, first.RatingKey, second.RatingKey)
	assert.Equal(t, keysOf(movies[0]), members(first))
	assert.Equal(t, keysOf(movies[1]), members(second))
}

// liveGUIDs is a MemberResolver over a server's own items: member i is
// item i, by the GUID Plex lists for it.
type liveGUIDs struct {
	kind  string
	items []api.Item
}

func (l liveGUIDs) member(i int) collections.Member {
	return collections.Member{Kind: l.kind, Name: "live-" + strconv.Itoa(i)}
}

func (l liveGUIDs) GUIDs(_ context.Context, _ string, members []collections.Member) (map[collections.Member]string, error) {
	out := map[collections.Member]string{}
	for i := range l.items {
		for _, m := range members {
			if m == l.member(i) {
				out[m] = l.items[i].GUID
			}
		}
	}
	return out, nil
}

// Smart collections of members, which two resources of one title need
// (the personal collections design, 2026-12-30, §4.4), against a real
// server (livePMSEnv) with a movie library of at least four movies and,
// for the second half, a show library of at least two shows; the server
// need not be claimed, though a claimed one also has the hubs checked. It
// makes five collections and deletes them, and marks one movie and one
// show watched through the admin API, then unmarks them. What it proves,
// each through Syncer.Sync:
//
//   - two resources of one title, with distinct members, are two smart
//     collections, each holding its own members, a label (and a topic
//     label) and a content rating, and a second pass changes nothing;
//   - unwatched: a movie leaves a movie collection once played, a show a
//     show collection once its episodes are (the field is
//     show.unwatchedLeaves, which the recorded Meta lists and no server had
//     been seen to take);
//   - sort random is accepted, and does not read as drift;
//   - a filter of 100 GUIDs in one PUT's query works;
//   - a normal collection of the same resource is deleted and made smart
//     when the resource asks for it, and a smart one none of whose
//     members Plex holds is deleted and not made.
func TestLiveSmartCollectionsOfMembersShareATitle(t *testing.T) {
	base := os.Getenv(livePMSEnv)
	if base == "" {
		t.Skipf("%s is not set", livePMSEnv)
	}
	ctx := t.Context()
	pms := &api.Client{BaseURL: base, Token: func() string { return "" }}
	machine, err := pms.Identity(ctx)
	require.NoError(t, err)
	sections, err := pms.Sections(ctx)
	require.NoError(t, err)

	var movieSection, showSection api.Section
	var movies, shows []api.Item
	for _, s := range sections {
		switch {
		case s.Type == "movie" && movieSection.Key == "":
			items, err := pms.SectionItems(ctx, s.Key, 1)
			require.NoError(t, err)
			if len(items) >= 4 {
				movieSection, movies = s, items
			}
		case s.Type == "show" && showSection.Key == "":
			items, err := pms.SectionItems(ctx, s.Key, 2)
			require.NoError(t, err)
			if len(items) >= 2 {
				showSection, shows = s, items
			}
		}
	}
	require.NotEmpty(t, movieSection.Key, "the server has no movie library of four movies")

	cleanup := func(rk string) {
		if rk != "" {
			t.Cleanup(func() { _ = pms.DeleteCollection(context.WithoutCancel(ctx), rk) })
		}
	}
	childKeys := func(rk string) []string {
		items, err := pms.CollectionChildren(ctx, rk)
		require.NoError(t, err)
		keys := make([]string, len(items))
		for i, it := range items {
			keys[i] = it.RatingKey
		}
		return keys
	}
	keys := func(of ...api.Item) []string {
		out := make([]string, len(of))
		for i, it := range of {
			out[i] = it.RatingKey
		}
		return out
	}
	// watch marks an item played (or not) as Plex Web does.
	watch := func(rk string, played bool) {
		verb := "scrobble"
		if !played {
			verb = "unscrobble"
		}
		req, err := http.NewRequestWithContext(context.WithoutCancel(ctx), http.MethodGet, base+"/:/"+verb+"?identifier=com.plexapp.plugins.library&key="+rk, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, verb)
	}
	spec := func(section api.Section, itemType, title string, l liveGUIDs, idx ...int) collections.Spec {
		var items []collections.Member
		for _, i := range idx {
			items = append(items, l.member(i))
		}
		return collections.Spec{Library: section.Title, Title: title, ItemType: itemType, Members: &collections.Members{Items: items, Smart: &collections.Smart{}}}
	}

	ml := liveGUIDs{kind: "Movie", items: movies}
	s := &collections.Syncer{PMS: pms, MachineID: machine, Members: ml, Now: time.Now}

	// Two resources of one title: two smart collections of their own members.
	const title = "One Title For Everyone (clustarr test)"
	a, b := spec(movieSection, "movie", title, ml, 0, 1), spec(movieSection, "movie", title, ml, 2, 3)
	a.Labels, b.Labels = []string{"clustarr-test-a"}, []string{"clustarr-test-b"}
	a.Topics, b.Topics = []string{"Westerns"}, []string{"Film Noir"}
	rated := "PG-13"
	a.ContentRating, b.ContentRating = &rated, &rated
	outA := s.Sync(ctx, "none", a, collections.Previous{})
	cleanup(outA.RatingKey)
	require.Equal(t, collections.ReasonCreated, outA.Reason, outA.Message)
	outB := s.Sync(ctx, "none", b, collections.Previous{})
	cleanup(outB.RatingKey)
	require.Equal(t, collections.ReasonCreated, outB.Reason, outB.Message)
	require.NotEqual(t, outA.RatingKey, outB.RatingKey)
	assert.ElementsMatch(t, keys(movies[0], movies[1]), childKeys(outA.RatingKey))
	assert.ElementsMatch(t, keys(movies[2], movies[3]), childKeys(outB.RatingKey))
	for _, c := range []struct {
		out    collections.Outcome
		labels []string
	}{{outA, []string{"clustarr-test-a", "Clustarr-topic-westerns"}}, {outB, []string{"clustarr-test-b", "Clustarr-topic-filmnoir"}}} {
		col, err := pms.Collection(ctx, c.out.RatingKey)
		require.NoError(t, err)
		assert.True(t, col.Smart)
		assert.Equal(t, title, col.Title)
		assert.Equal(t, "PG-13", col.ContentRating)
		var held []string
		for _, l := range col.Labels {
			held = append(held, l.Tag)
		}
		for _, want := range c.labels {
			assert.Contains(t, lowerAll(held), strings.ToLower(want), "labels on a smart collection read back")
		}
	}
	// A second pass, with the recorded state, writes nothing: Plex keeps
	// the filter as it was sent.
	again := s.Sync(ctx, "none", a, collections.Previous{RatingKey: outA.RatingKey, Labels: outA.Labels, ContentRating: outA.ContentRating})
	assert.Empty(t, again.PutBack, again.Message)
	assert.Equal(t, collections.ReasonSynced, again.Reason, again.Message)

	// Adoption by label, as after a lost status: a new Syncer pass with no
	// recorded key finds a's collection by its label, and not b's.
	adopted := s.Sync(ctx, "none", a, collections.Previous{})
	assert.Equal(t, collections.ReasonAdopted, adopted.Reason, adopted.Message)
	assert.Equal(t, outA.RatingKey, adopted.RatingKey)

	// sort=random is a sort of both libraries, and reads as no drift.
	rnd := spec(movieSection, "movie", "Random (clustarr test)", ml, 0, 1, 2, 3)
	rnd.Sort = &collections.Sort{Field: "random"}
	outR := s.Sync(ctx, "none", rnd, collections.Previous{})
	cleanup(outR.RatingKey)
	require.Equal(t, collections.ReasonCreated, outR.Reason, outR.Message)
	assert.ElementsMatch(t, keys(movies[:4]...), childKeys(outR.RatingKey))
	again = s.Sync(ctx, "none", rnd, collections.Previous{RatingKey: outR.RatingKey})
	assert.Empty(t, again.PutBack, again.Message)

	// Unwatched: a movie played leaves.
	un := spec(movieSection, "movie", "Unwatched (clustarr test)", ml, 0, 1, 2, 3)
	un.Members.Smart.Unwatched = true
	outU := s.Sync(ctx, "none", un, collections.Previous{})
	cleanup(outU.RatingKey)
	require.Equal(t, collections.ReasonCreated, outU.Reason, outU.Message)
	if !assert.Contains(t, childKeys(outU.RatingKey), movies[0].RatingKey, "the movie to play is unwatched to begin with") {
		t.Skip("the first movie is already watched on this server")
	}
	watch(movies[0].RatingKey, true)
	t.Cleanup(func() { watch(movies[0].RatingKey, false) })
	require.Eventually(t, func() bool {
		return !slices.Contains(childKeys(outU.RatingKey), movies[0].RatingKey)
	}, 10*time.Second, 250*time.Millisecond, "a watched movie leaves an unwatched smart collection")
	again = s.Sync(ctx, "none", un, collections.Previous{RatingKey: outU.RatingKey})
	assert.Empty(t, again.PutBack, again.Message)

	// A hundred GUIDs in one filter: the PUT's query takes it, and the
	// collection holds the library's items among them, the padding naming
	// no item.
	var hundred []string
	for _, m := range movies[:min(len(movies), 100)] {
		hundred = append(hundred, m.GUID)
	}
	for i := len(hundred); i < 100; i++ {
		hundred = append(hundred, fmt.Sprintf("plex://movie/%024x", i))
	}
	meta, err := pms.SectionMeta(ctx, movieSection.Key)
	require.NoError(t, err)
	q, err := collections.CompileMembers("movie", hundred, collections.Smart{}, nil, meta, collections.Carry{})
	require.NoError(t, err)
	big, err := pms.CreateCollection(ctx, movieSection.Key, 1, "Hundred (clustarr test)", collections.SmartURI(machine, movieSection.Key, q), true)
	require.NoError(t, err)
	cleanup(big.RatingKey)
	assert.Len(t, childKeys(big.RatingKey), min(len(movies), 100))
	require.NoError(t, pms.SetCollectionFilter(ctx, big.RatingKey, collections.SmartURI(machine, movieSection.Key, q)), "the same filter in a PUT's query")

	// A form change: a normal collection of the resource is deleted and a
	// smart one made, and a hub it had goes with it where the server lists
	// hubs (a claimed one does).
	form := spec(movieSection, "movie", "Form (clustarr test)", ml, 0, 1)
	form.Members.Smart = nil
	outN := s.Sync(ctx, "none", form, collections.Previous{})
	cleanup(outN.RatingKey)
	require.Equal(t, collections.ReasonCreated, outN.Reason, outN.Message)
	hubID := "custom.collection." + movieSection.Key + "." + outN.RatingKey
	_, hubsErr := pms.ManagedHubs(ctx, movieSection.Key)
	if hubsErr == nil {
		require.NoError(t, pms.CreateManagedHub(ctx, movieSection.Key, outN.RatingKey, api.ManagedHub{Recommended: true}))
	}
	form.Members.Smart = &collections.Smart{}
	outF := s.Sync(ctx, "none", form, collections.Previous{RatingKey: outN.RatingKey})
	cleanup(outF.RatingKey)
	require.Equal(t, collections.ReasonCreated, outF.Reason, outF.Message)
	assert.NotEqual(t, outN.RatingKey, outF.RatingKey)
	_, err = pms.Collection(ctx, outN.RatingKey)
	assert.ErrorIs(t, err, api.ErrNotFound, "the normal collection is gone")
	col, err := pms.Collection(ctx, outF.RatingKey)
	require.NoError(t, err)
	assert.True(t, col.Smart)
	if hubsErr == nil {
		hubs, err := pms.ManagedHubs(ctx, movieSection.Key)
		require.NoError(t, err)
		for _, h := range hubs {
			assert.NotEqual(t, hubID, h.Identifier, "the deleted collection's hub went with it")
		}
	} else {
		t.Logf("hubs not read (%v): the hub left by a form change is not checked", hubsErr)
	}

	// None of the members is in Plex: the collection is deleted, and none
	// is made.
	none := form
	none.Members = &collections.Members{Items: []collections.Member{{Kind: "Movie", Name: "not-in-plex"}}, Smart: &collections.Smart{}}
	outW := s.Sync(ctx, "none", none, collections.Previous{RatingKey: outF.RatingKey})
	assert.Equal(t, collections.ReasonWaiting, outW.Reason, outW.Message)
	assert.Empty(t, outW.RatingKey)
	_, err = pms.Collection(ctx, outF.RatingKey)
	assert.ErrorIs(t, err, api.ErrNotFound)

	// A show library: unwatched is show.unwatchedLeaves.
	if showSection.Key == "" {
		t.Log("the server has no show library of two shows: the show half is not run")
		return
	}
	sl := liveGUIDs{kind: "Series", items: shows}
	sh := spec(showSection, "show", "Unwatched Shows (clustarr test)", sl, 0, 1)
	sh.Members.Smart.Unwatched = true
	sh.Sort = &collections.Sort{Field: "random"}
	outS := (&collections.Syncer{PMS: pms, MachineID: machine, Members: sl, Now: time.Now}).Sync(ctx, "none", sh, collections.Previous{})
	cleanup(outS.RatingKey)
	require.Equal(t, collections.ReasonCreated, outS.Reason, outS.Message)
	if !assert.Contains(t, childKeys(outS.RatingKey), shows[0].RatingKey, "the show to play has an episode left to begin with") {
		t.Skip("the first show is already watched on this server")
	}
	watch(shows[0].RatingKey, true)
	t.Cleanup(func() { watch(shows[0].RatingKey, false) })
	require.Eventually(t, func() bool {
		return !slices.Contains(childKeys(outS.RatingKey), shows[0].RatingKey)
	}, 10*time.Second, 250*time.Millisecond, "a watched show leaves an unwatched smart collection")
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}
