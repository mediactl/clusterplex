package collections_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/mediactl/clusterplex/pkg/plex/api"
	"github.com/mediactl/clusterplex/pkg/plex/collections"
)

// movieHubs are a movie library's hubs as Plex ships them, with one
// collection's hub (ratingKey a24) in fourth place.
func movieHubs(a24 string) []api.ManagedHub {
	return []api.ManagedHub{
		{Identifier: "movie.recentlyadded", Title: "Recently Added Movies", Recommended: true, OwnHome: true, SharedHome: true},
		{Identifier: "movie.recentlyreleased", Title: "Recently Released Movies", Recommended: true},
		{Identifier: "movie.inprogress", Title: "Continue Watching", Recommended: true},
		{Identifier: "custom.collection.1." + a24, Title: "A24", Recommended: true, OwnHome: true, SharedHome: true},
		{Identifier: "movie.genre", Title: "More in Genre", Recommended: true},
	}
}

func hubSyncer(f *fakePMS) *collections.HubSyncer {
	return &collections.HubSyncer{PMS: f.client()}
}

// hubWrites are the writes under a section's managed hubs.
func hubWrites(f *fakePMS) []string {
	var out []string
	for _, w := range f.allWrites() {
		if strings.HasPrefix(w.Path, "/hubs/") {
			line := w.Method + " " + w.Path
			if q := w.Query.Encode(); q != "" {
				line += "?" + q
			}
			out = append(out, line)
		}
	}
	return out
}

func TestHubLayoutPutsListedHubsFirstWithTheFewestMoves(t *testing.T) {
	f := newFakePMS(t)
	a24 := f.add(fakeCollection{Section: "1", Title: "A24", Subtype: "movie"})
	f.setHubs("1", movieHubs(a24)...)
	in := collections.HubInput{
		Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Collection: "a24", LibraryRecommended: true, Home: true, FriendsHome: true},
			{Identifier: "movie.recentlyreleased", LibraryRecommended: true},
		}},
		Collections: []collections.HeldCollection{{Name: "a24", Library: "Clustarr Movies", RatingKey: a24}},
	}
	s := hubSyncer(f)

	out := s.Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Equal(t, "1", out.SectionKey)
	assert.Equal(t, []string{
		"custom.collection.1." + a24, "movie.recentlyreleased",
		"movie.recentlyadded", "movie.inprogress", "movie.genre",
	}, f.hubOrder("1"), "the listed first, in the layout's order; the rest as Plex had them")
	writes := hubWrites(f)
	require.Len(t, writes, 2, "two hubs are out of place and two moves put them right: %v", writes)
	assert.Equal(t, "PUT /hubs/sections/1/manage/custom.collection.1."+a24+"/move", writes[0], "first place names no hub to follow")
	for _, w := range writes {
		assert.Contains(t, w, "/move", "no visibility differs, so none is written")
	}
	require.Len(t, out.Hubs, 5)
	assert.Equal(t, collections.HubStatus{
		Identifier: "custom.collection.1." + a24, Title: "A24", Kind: "collection", Collection: "a24", RatingKey: a24,
		LibraryRecommended: true, Home: true, FriendsHome: true,
	}, out.Hubs[0])
	assert.Equal(t, collections.HubStatus{
		Identifier: "movie.recentlyreleased", Title: "Recently Released Movies", Kind: "builtin", LibraryRecommended: true,
	}, out.Hubs[1])

	// An idle layout costs one read of the hubs and no write.
	before, gets := len(f.allWrites()), f.got("/hubs/sections/1/manage")
	out = s.Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Len(t, f.allWrites(), before)
	assert.Equal(t, gets+1, f.got("/hubs/sections/1/manage"))
	assert.Equal(t, 1, f.got("/library/sections/all"), "the sections are read once and kept")
	assert.Len(t, out.Hubs, 5)
}

func TestHubLayoutSetsOnlyAListedHubsVisibilityWhereItDiffers(t *testing.T) {
	f := newFakePMS(t)
	a24 := f.add(fakeCollection{Section: "1", Title: "A24", Subtype: "movie"})
	f.setHubs("1", movieHubs(a24)...)
	in := collections.HubInput{Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
		{Identifier: "movie.recentlyadded", LibraryRecommended: true, Home: true, FriendsHome: true},
		{Identifier: "movie.recentlyreleased", Home: true},
	}}}

	out := hubSyncer(f).Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Equal(t, []string{
		"PUT /hubs/sections/1/manage/movie.recentlyreleased?promotedToOwnHome=1&promotedToRecommended=0&promotedToSharedHome=0",
	}, hubWrites(f), "the order already holds, and one hub's visibility differs")
	assert.Equal(t, [3]bool{false, true, false}, f.hub("1", "movie.recentlyreleased").Promoted())
	assert.Equal(t, [3]bool{true, true, true}, f.hub("1", "custom.collection.1."+a24).Promoted(), "a hub the layout does not list is not touched")
	assert.True(t, out.Hubs[1].Home)
	assert.False(t, out.Hubs[1].LibraryRecommended)
}

func TestHubLayoutMakesACollectionsHubAndPlacesIt(t *testing.T) {
	f := newFakePMS(t)
	a24 := f.add(fakeCollection{Section: "1", Title: "A24", Subtype: "movie"})
	ghibli := f.add(fakeCollection{Section: "1", Title: "Studio Ghibli", Subtype: "movie"})
	up := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie"})
	f.setHubs("1", movieHubs(a24)...)
	in := collections.HubInput{
		Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Identifier: "movie.recentlyadded", LibraryRecommended: true, Home: true, FriendsHome: true},
			{CollectionTitle: "studio ghibli", LibraryRecommended: true},
			{Collection: "up"},
		}},
		Collections: []collections.HeldCollection{{Name: "up", Library: "Clustarr Movies", RatingKey: up}},
	}

	out := hubSyncer(f).Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	posts := f.writesTo("POST /hubs/sections/1/manage")
	require.Len(t, posts, 2)
	assert.Equal(t, ghibli, posts[0].Query.Get("metadataItemId"))
	assert.Equal(t, "1", posts[0].Query.Get("promotedToRecommended"))
	assert.Equal(t, up, posts[1].Query.Get("metadataItemId"))
	assert.Equal(t, "0", posts[1].Query.Get("promotedToRecommended"), "a hub promoted nowhere is still made, to be ordered")
	assert.Equal(t, []string{
		"movie.recentlyadded", "custom.collection.1." + ghibli, "custom.collection.1." + up,
		"movie.recentlyreleased", "movie.inprogress", "custom.collection.1." + a24, "movie.genre",
	}, f.hubOrder("1"))
	assert.Len(t, f.writesTo("PUT /hubs/sections/1/manage/"), 2, "the two new hubs are moved up from the end")
	assert.Equal(t, collections.HubStatus{
		Identifier: "custom.collection.1." + ghibli, Title: "Studio Ghibli", Kind: "collection", RatingKey: ghibli, LibraryRecommended: true,
	}, out.Hubs[1], "a collection no resource holds names none")
	assert.Equal(t, "up", out.Hubs[2].Collection)
}

func TestHubLayoutNamesAnUntitledCollectionHubFromItsCollection(t *testing.T) {
	f := newFakePMS(t)
	f.untitledHubs = true
	up := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie"})
	f.setHubs("1", movieHubs("77")[:2]...)
	out := hubSyncer(f).Sync(t.Context(), collections.HubInput{
		Spec:        collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{{Collection: "up", Home: true}}},
		Collections: []collections.HeldCollection{{Name: "up", Library: "Clustarr Movies", RatingKey: up}},
	})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Equal(t, "UP", out.Hubs[0].Title)
}

func TestHubLayoutSkipsWhatItCannotResolveAndAppliesTheRest(t *testing.T) {
	f := newFakePMS(t)
	a24 := f.add(fakeCollection{Section: "1", Title: "A24", Subtype: "movie"})
	f.add(fakeCollection{Section: "1", Title: "Twins", Subtype: "movie"})
	f.add(fakeCollection{Section: "1", Title: "twins", Subtype: "movie"})
	tv := f.add(fakeCollection{Section: "2", Title: "Anime", Subtype: "show"})
	f.setHubs("1", movieHubs(a24)...)
	held := []collections.HeldCollection{
		{Name: "pending", Library: "Clustarr Movies"},
		{Name: "anime", Library: "Clustarr TV", RatingKey: tv},
	}
	for name, tc := range map[string]struct {
		entry  collections.HubEntry
		reason string
		says   string
	}{
		"unknown identifier":     {collections.HubEntry{Identifier: "movie.nope"}, collections.ReasonUnknownIdentifier, `"movie.nope"`},
		"no ratingKey yet":       {collections.HubEntry{Collection: "pending"}, collections.ReasonCollectionNotReady, `"pending"`},
		"no such resource":       {collections.HubEntry{Collection: "ghost"}, collections.ReasonCollectionNotReady, `"ghost"`},
		"another library's":      {collections.HubEntry{Collection: "anime"}, collections.ReasonInvalidEntry, `"anime"`},
		"title not found":        {collections.HubEntry{CollectionTitle: "Nope"}, collections.ReasonCollectionNotFound, `"Nope"`},
		"title ambiguous":        {collections.HubEntry{CollectionTitle: "Twins"}, collections.ReasonCollectionAmbiguous, `"Twins"`},
		"two kinds in one entry": {collections.HubEntry{Identifier: "movie.genre", Collection: "a24"}, collections.ReasonInvalidEntry, "hubs[0]"},
		"no kind at all":         {collections.HubEntry{Home: true}, collections.ReasonInvalidEntry, "hubs[0]"},
	} {
		t.Run(name, func(t *testing.T) {
			f.setHubs("1", movieHubs(a24)...)
			out := hubSyncer(f).Sync(t.Context(), collections.HubInput{
				Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
					tc.entry, {Identifier: "movie.genre", LibraryRecommended: true},
				}},
				Collections: held,
			})
			assert.Equal(t, tc.reason, out.Reason, out.Message)
			assert.Contains(t, out.Message, tc.says)
			assert.Equal(t, "movie.genre", f.hubOrder("1")[0], "the entry that resolves is still placed")
			assert.Len(t, out.Hubs, 5, "and Plex's hubs are still reported")
		})
	}

	t.Run("the same hub twice", func(t *testing.T) {
		out := hubSyncer(f).Sync(t.Context(), collections.HubInput{Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Identifier: "movie.genre", LibraryRecommended: true}, {Identifier: "movie.genre"},
		}}})
		assert.Equal(t, collections.ReasonInvalidEntry, out.Reason, out.Message)
		assert.True(t, f.hub("1", "movie.genre").Recommended, "the first mention stands")
	})
}

func TestHubLayoutLibraryNotFoundAndPlexAway(t *testing.T) {
	f := newFakePMS(t)
	f.setHubs("1", movieHubs("77")...)
	out := hubSyncer(f).Sync(t.Context(), collections.HubInput{Spec: collections.HubLayoutSpec{Library: "Music"}})
	assert.Equal(t, collections.ReasonLibraryNotFound, out.Reason, out.Message)
	assert.False(t, out.Known)
	assert.Empty(t, f.allWrites())

	// An unclaimed server lists no hubs to manage.
	f.failNext("GET /hubs/sections/1/manage", http.StatusNotFound)
	out = hubSyncer(f).Sync(t.Context(), collections.HubInput{Spec: collections.HubLayoutSpec{Library: "Clustarr Movies"}})
	assert.Equal(t, collections.ReasonPlexUnavailable, out.Reason, out.Message)
	assert.Contains(t, out.Message, "claimed")
	assert.False(t, out.Known)

	f.failNext("PUT /hubs/sections/1/manage/movie.genre/move", http.StatusInternalServerError)
	out = hubSyncer(f).Sync(t.Context(), collections.HubInput{Spec: collections.HubLayoutSpec{
		Library: "Clustarr Movies", Hubs: []collections.HubEntry{{Identifier: "movie.genre", LibraryRecommended: true}},
	}})
	assert.Equal(t, collections.ReasonPlexUnavailable, out.Reason, out.Message)
}

func TestHubLayoutResetsThenAppliesTheLayout(t *testing.T) {
	f := newFakePMS(t)
	a24 := f.add(fakeCollection{Section: "1", Title: "A24", Subtype: "movie"})
	f.setHubs("1", movieHubs(a24)...)
	// A person's customization, which the reset undoes.
	f.hubs["1"][1].Recommended = false
	f.hubs["1"][0], f.hubs["1"][2] = f.hubs["1"][2], f.hubs["1"][0]
	in := collections.HubInput{
		Reset: true,
		Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Identifier: "movie.genre", LibraryRecommended: true},
		}},
	}

	out := hubSyncer(f).Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.True(t, out.ResetDone)
	writes := hubWrites(f)
	require.NotEmpty(t, writes)
	assert.Equal(t, "DELETE /hubs/sections/1/manage", writes[0], "the reset comes before anything the layout asks")
	assert.Equal(t, []string{"movie.genre", "movie.recentlyadded", "movie.recentlyreleased", "movie.inprogress"}, f.hubOrder("1"),
		"Plex's own list again, without the collection's hub, then the layout's order")
	assert.True(t, f.hub("1", "movie.recentlyreleased").Recommended)

	// A reset Plex refuses is not done, and nothing else is tried.
	f.failNext("DELETE /hubs/sections/1/manage", http.StatusInternalServerError)
	before := len(f.allWrites())
	out = hubSyncer(f).Sync(t.Context(), in)
	assert.Equal(t, collections.ReasonPlexUnavailable, out.Reason)
	assert.False(t, out.ResetDone)
	assert.Len(t, f.allWrites(), before+1)
}

func TestHubLayoutCapsTheHubsItReports(t *testing.T) {
	f := newFakePMS(t)
	var hubs []api.ManagedHub
	for i := range 205 {
		hubs = append(hubs, api.ManagedHub{Identifier: "custom.collection.1." + string(rune('a'+i%26)) + strings.Repeat("x", i/26), Title: strings.Repeat("t", 300)})
	}
	f.setHubs("1", hubs...)
	out := hubSyncer(f).Sync(t.Context(), collections.HubInput{Spec: collections.HubLayoutSpec{Library: "Clustarr Movies"}})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Len(t, out.Hubs, 200)
	assert.Len(t, out.Hubs[0].Title, 256)
	assert.Contains(t, out.Message, "205")
}

func TestHubLayoutFindsALibraryByAFormerName(t *testing.T) {
	f := newFakePMS(t)
	f.sections[0].Title = "Movies"
	f.setHubs("1", movieHubs("77")...)
	s := hubSyncer(f)
	s.Sections = func(all []api.Section, title string) []api.Section {
		if title == "Clustarr Movies" {
			return all[:1]
		}
		return nil
	}
	out := s.Sync(t.Context(), collections.HubInput{Spec: collections.HubLayoutSpec{Library: "Clustarr Movies"}})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Equal(t, "1", out.SectionKey)
}

func TestPlanMovesIsTheFewest(t *testing.T) {
	for _, tc := range []struct {
		current, target []string
		want            [][2]string
	}{
		{[]string{"a", "b", "c"}, []string{"a", "b", "c"}, nil},
		{[]string{"a", "b", "c"}, []string{"c", "a", "b"}, [][2]string{{"c", ""}}},
		{[]string{"a", "b", "c", "d"}, []string{"b", "c", "d", "a"}, [][2]string{{"a", "d"}}},
		{[]string{"a", "b", "c", "d"}, []string{"d", "c", "b", "a"}, [][2]string{{"d", ""}, {"c", "d"}, {"b", "c"}}},
		{[]string{"a", "b", "c", "d", "e"}, []string{"a", "d", "b", "c", "e"}, [][2]string{{"d", "a"}}},
	} {
		got := collections.PlanMoves(tc.current, tc.target)
		assert.Equal(t, tc.want, got, "%v -> %v", tc.current, tc.target)
		// Applying them gives the target.
		order := append([]string(nil), tc.current...)
		for _, m := range got {
			i := indexOf(order, m[0])
			order = append(order[:i], order[i+1:]...)
			to := 0
			if m[1] != "" {
				to = indexOf(order, m[1]) + 1
			}
			order = append(order[:to], append([]string{m[0]}, order[to:]...)...)
		}
		assert.Equal(t, tc.target, order)
	}
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func TestACollectionALayoutListsLeavesItsVisibilityToTheLayout(t *testing.T) {
	f := newFakePMS(t)
	rk := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP")})
	spec := up()
	spec.Visibility = &collections.Visibility{LibraryRecommended: true, Home: true}

	out := syncer(f).Sync(t.Context(), ns, spec, collections.Previous{RatingKey: rk, HubLayout: true})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Empty(t, hubWrites(f), "a PlexHubLayout lists the collection: its hub is the layout's")
	assert.Zero(t, f.got("/hubs/sections/1/manage"))

	out = syncer(f).Sync(t.Context(), ns, spec, collections.Previous{RatingKey: rk})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Len(t, hubWrites(f), 1, "one no layout lists is as before")
}

func TestACollectionFindsItsLibraryByAFormerName(t *testing.T) {
	f := newFakePMS(t)
	f.sections[0].Title = "Movies"
	rk := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP")})
	s := syncer(f)

	out := s.Sync(t.Context(), ns, up(), collections.Previous{RatingKey: rk})
	assert.Equal(t, collections.ReasonLibraryNotFound, out.Reason, "without the former names, the old title names nothing")

	s.Sections = func(all []api.Section, title string) []api.Section {
		if title == "Clustarr Movies" {
			return all[:1]
		}
		return nil
	}
	out = s.Sync(t.Context(), ns, up(), collections.Previous{RatingKey: rk})
	assert.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
}

// recommendedMovies is a movie library with one plain collection's hub and
// the recommender's: the owner's own and its two rows, another person's,
// one promoted nowhere (no hub), one of another library and one that holds
// no Plex collection yet. Plex has the recommender's hubs last, out of
// order, each promoted where its collection says.
func recommendedMovies(t *testing.T) (*fakePMS, map[string]string, []collections.HeldCollection) {
	t.Helper()
	f := newFakePMS(t)
	rk := map[string]string{}
	for _, name := range []string{"a24", "rec-owner", "rec-owner-seed", "rec-owner-next", "rec-nick", "rec-hidden"} {
		rk[name] = f.add(fakeCollection{Section: "1", Title: name, Subtype: "movie"})
	}
	rk["rec-shows"] = f.add(fakeCollection{Section: "2", Title: "rec-shows", Subtype: "show"})
	hub := func(name string, lib, own, shared bool) api.ManagedHub {
		return api.ManagedHub{Identifier: "custom.collection.1." + rk[name], Title: name, Recommended: lib, OwnHome: own, SharedHome: shared}
	}
	f.setHubs("1", append(movieHubs(rk["a24"]),
		hub("rec-nick", false, false, true),
		hub("rec-owner-next", true, true, false),
		hub("rec-owner-seed", true, true, false),
		hub("rec-owner", true, true, false),
	)...)
	held := []collections.HeldCollection{
		{Name: "a24", Library: "Clustarr Movies", RatingKey: rk["a24"]},
		// The seed row is the older of the two: the recommender's order
		// of the rows is what places them, not their age.
		{Name: "rec-owner-seed", Library: "Clustarr Movies", RatingKey: rk["rec-owner-seed"], Recommended: true, Parent: "rec-owner"},
		{Name: "rec-owner", Library: "Clustarr Movies", RatingKey: rk["rec-owner"], Recommended: true, Rows: []string{"rec-owner-next", "rec-owner-seed"}},
		{Name: "rec-owner-next", Library: "Clustarr Movies", RatingKey: rk["rec-owner-next"], Recommended: true, Parent: "rec-owner"},
		{Name: "rec-nick", Library: "Clustarr Movies", RatingKey: rk["rec-nick"], Recommended: true},
		{Name: "rec-hidden", Library: "Clustarr Movies", RatingKey: rk["rec-hidden"], Recommended: true},
		{Name: "rec-shows", Library: "Clustarr TV", RatingKey: rk["rec-shows"], Recommended: true},
		{Name: "rec-new", Library: "Clustarr Movies", Recommended: true},
	}
	return f, rk, held
}

func TestHubLayoutPlacesEveryRecommendedCollectionWhereTheRecommendedEntryIs(t *testing.T) {
	f, rk, held := recommendedMovies(t)
	id := func(name string) string { return "custom.collection.1." + rk[name] }
	before := map[string][3]bool{}
	for _, name := range []string{"rec-owner", "rec-owner-next", "rec-owner-seed", "rec-nick"} {
		before[name] = f.hub("1", id(name)).Promoted()
	}
	in := collections.HubInput{
		Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Identifier: "movie.recentlyadded", LibraryRecommended: true, Home: true, FriendsHome: true},
			{Recommended: true},
			{Collection: "a24", LibraryRecommended: true, Home: true, FriendsHome: true},
		}},
		Collections: held,
	}
	s := hubSyncer(f)

	out := s.Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Equal(t, []string{
		"movie.recentlyadded",
		id("rec-owner"), id("rec-owner-next"), id("rec-owner-seed"), id("rec-nick"),
		id("a24"),
		"movie.recentlyreleased", "movie.inprogress", "movie.genre",
	}, f.hubOrder("1"), "a person's own, then its rows as the recommender orders them, person after person, where the entry is")
	for _, w := range hubWrites(f) {
		assert.Contains(t, w, "/move", "the entry gives a place and writes no visibility: %s", w)
	}
	for name, want := range before {
		assert.Equal(t, want, f.hub("1", id(name)).Promoted(), "%s is promoted where its collection said", name)
	}
	assert.Empty(t, f.writesTo("POST /hubs/sections/1/manage"), "a collection promoted nowhere is given no hub")

	marked := map[string]bool{}
	for _, h := range out.Hubs {
		if h.Recommended {
			marked[h.Collection] = true
		}
	}
	assert.Equal(t, map[string]bool{"rec-owner": true, "rec-owner-next": true, "rec-owner-seed": true, "rec-nick": true}, marked,
		"the status says which hubs are the recommender's")

	// Idle: one read, no write.
	writes := len(f.allWrites())
	out = s.Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Len(t, f.allWrites(), writes)

	// A row made since lands in the block with no edit of the layout.
	rk["rec-nick-next"] = f.add(fakeCollection{Section: "1", Title: "rec-nick-next", Subtype: "movie"})
	f.setHubs("1", append(f.hubs["1"], api.ManagedHub{Identifier: id("rec-nick-next"), Title: "rec-nick-next", SharedHome: true})...)
	in.Collections = append(in.Collections, collections.HeldCollection{
		Name: "rec-nick-next", Library: "Clustarr Movies", RatingKey: rk["rec-nick-next"], Recommended: true, Parent: "rec-nick",
	})
	out = s.Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Equal(t, []string{
		"movie.recentlyadded",
		id("rec-owner"), id("rec-owner-next"), id("rec-owner-seed"), id("rec-nick"), id("rec-nick-next"),
		id("a24"),
	}, f.hubOrder("1")[:7])
}

func TestHubLayoutLeavesTheRecommendedCollectionsUnlistedWithoutTheEntry(t *testing.T) {
	f, rk, held := recommendedMovies(t)
	order := f.hubOrder("1")
	in := collections.HubInput{
		Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Identifier: "movie.recentlyadded", LibraryRecommended: true, Home: true, FriendsHome: true},
		}},
		Collections: held,
	}
	out := hubSyncer(f).Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Equal(t, order, f.hubOrder("1"), "unlisted, they keep Plex's order after the listed")
	assert.Empty(t, hubWrites(f))
	last := out.Hubs[len(out.Hubs)-1]
	assert.Equal(t, "rec-owner", last.Collection)
	assert.True(t, last.Recommended, "and the status marks them all the same")
	assert.Equal(t, rk["rec-owner"], last.RatingKey)
}

func TestARecommendedCollectionWithAnEntryOfItsOwnIsThatEntrys(t *testing.T) {
	f, rk, held := recommendedMovies(t)
	id := func(name string) string { return "custom.collection.1." + rk[name] }
	in := collections.HubInput{
		Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Recommended: true},
			{Identifier: "movie.recentlyadded", LibraryRecommended: true, Home: true, FriendsHome: true},
			{Collection: "rec-nick", LibraryRecommended: true},
		}},
		Collections: held,
	}
	out := hubSyncer(f).Sync(t.Context(), in)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Equal(t, []string{
		id("rec-owner"), id("rec-owner-next"), id("rec-owner-seed"), "movie.recentlyadded", id("rec-nick"),
	}, f.hubOrder("1")[:5], "its own entry places it, and the recommended entry leaves it out")
	assert.Equal(t, [3]bool{true, false, false}, f.hub("1", id("rec-nick")).Promoted(), "and promotes it where the layout says")
	assert.Equal(t, [3]bool{true, true, false}, f.hub("1", id("rec-owner")).Promoted())
}

func TestHubLayoutRefusesTheRecommendedEntryTwiceOrBesideAName(t *testing.T) {
	f, rk, held := recommendedMovies(t)
	id := func(name string) string { return "custom.collection.1." + rk[name] }
	in := collections.HubInput{
		Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Recommended: true},
			{Recommended: true},
			{Identifier: "movie.genre", Recommended: true, LibraryRecommended: true},
		}},
		Collections: held,
	}
	out := hubSyncer(f).Sync(t.Context(), in)
	assert.Equal(t, collections.ReasonInvalidEntry, out.Reason)
	assert.Contains(t, out.Message, "hubs[1]: the recommended collections are listed once")
	assert.Contains(t, out.Message, "hubs[2]: exactly one of identifier, collection, collectionTitle and recommended is stated, not 2")
	assert.Equal(t, []string{id("rec-owner"), id("rec-owner-next"), id("rec-owner-seed"), id("rec-nick")}, f.hubOrder("1")[:4],
		"the first one is applied all the same")
}

func TestHeldCollectionOfReadsWhichCollectionsAreTheRecommenders(t *testing.T) {
	yes := true
	own := plexCollection("recommended-movies-1", time.Now(), map[string]any{
		"library": "Movies", "title": "Recommended Movies for A", "itemType": "movie",
		"recommended": map[string]any{"users": []any{"a"}, "limit": int64(20), "rows": int64(3)},
	})
	// A person's collection made from a declaration for everyone is owned
	// by the declaration, and is nobody's row.
	own.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "catalog.clustarr.io/v1alpha1", Kind: "PlexCollection", Name: "recommended-movies", Controller: &yes}})
	require.NoError(t, unstructured.SetNestedField(own.Object, "70", "status", "ratingKey"))
	require.NoError(t, unstructured.SetNestedSlice(own.Object, []any{
		map[string]any{"kind": "top", "key": "top", "title": "Top picks"},
		map[string]any{"kind": "next", "key": "next", "title": "Up next", "collection": "recommended-movies-1-next"},
		map[string]any{"kind": "seed", "key": "seed-m9", "title": "Because you liked", "collection": "recommended-movies-1-seed-m9"},
	}, "status", "recommended", "rows"))
	assert.Equal(t, collections.HeldCollection{
		Name: "recommended-movies-1", Library: "Movies", RatingKey: "70", Recommended: true,
		Rows: []string{"recommended-movies-1-next", "recommended-movies-1-seed-m9"},
	}, collections.HeldCollectionOf(own))

	row := plexCollection("recommended-movies-1-next", time.Now(), map[string]any{
		"library": "Movies", "title": "Up next", "itemType": "movie", "members": map[string]any{"items": []any{}},
	})
	row.SetLabels(map[string]string{collections.RecommendFamilyLabel: "uid-1", "clustarr.io/recommend-row": "next"})
	row.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "catalog.clustarr.io/v1alpha1", Kind: "PlexCollection", Name: "recommended-movies-1", Controller: &yes}})
	assert.Equal(t, collections.HeldCollection{
		Name: "recommended-movies-1-next", Library: "Movies", Recommended: true, Parent: "recommended-movies-1",
	}, collections.HeldCollectionOf(row))

	plain := heldCollection("a24", "Movies", "12")
	assert.Equal(t, collections.HeldCollection{Name: "a24", Library: "Movies", RatingKey: "12"}, collections.HeldCollectionOf(plain))
}

// A withdrawn recommended collection holds no ratingKey: the recommended
// entry skips it, and an entry naming it is refused alone while the layout
// applies the rest.
func TestHubLayoutCopesWithACollectionThatHoldsNoRatingKey(t *testing.T) {
	f, _, held := recommendedMovies(t)
	order := f.hubOrder("1")
	held = append(held, collections.HeldCollection{Name: "withdrawn", Library: "Clustarr Movies", Recommended: true})
	in := collections.HubInput{
		Spec: collections.HubLayoutSpec{Library: "Clustarr Movies", Hubs: []collections.HubEntry{
			{Recommended: true},
			{Collection: "withdrawn"},
		}},
		Collections: held,
	}
	out := hubSyncer(f).Sync(t.Context(), in)
	assert.Len(t, f.hubOrder("1"), len(order), "no hub is made or lost for it")
	assert.True(t, strings.HasPrefix(f.hubOrder("1")[0], "custom.collection.1."), "the recommended entry placed the rest")
	for _, h := range out.Hubs {
		assert.NotEqual(t, "withdrawn", h.Collection)
	}
	assert.NotContains(t, out.Message, "ratingKey 9", "no write was made for it")
	assert.NotEqual(t, collections.ReasonPlexUnavailable, out.Reason, out.Message)
}
