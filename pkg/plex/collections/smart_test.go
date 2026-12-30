package collections_test

import (
	"net/url"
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

// smartGhibli is the Ghibli collection kept in Plex as a smart collection
// of its members.
func smartGhibli(members ...collections.Member) collections.Spec {
	s := ghibli(members...)
	s.Members.Smart = &collections.Smart{}
	return s
}

// guidsOf are the GUIDs a smart collection's filter names.
func guidsOf(t *testing.T, content string) []string {
	t.Helper()
	_, q, ok := strings.Cut(content, "?")
	require.True(t, ok, content)
	vals, err := url.ParseQuery(q)
	require.NoError(t, err)
	var out []string
	for _, v := range vals["guid"] {
		out = append(out, strings.Split(v, ",")...)
	}
	return out
}

// noWriteNamesNoGUID is the dangerous mistake: a filter whose guid list is
// empty (or has no guid rule at all) matches the whole library. It holds
// every write the fake PMS recorded to that.
func noWriteNamesNoGUID(t *testing.T, f *fakePMS) {
	t.Helper()
	for _, w := range f.allWrites() {
		uri := w.Query.Get("uri")
		if !strings.Contains(uri, "/sections/") {
			continue // a normal collection's items
		}
		got := guidsOf(t, uri)
		require.NotEmpty(t, got, "%s %s wrote a filter of no members: %s", w.Method, w.Path, uri)
		for _, g := range got {
			require.NotEmpty(t, g, "%s %s wrote an empty guid: %s", w.Method, w.Path, uri)
		}
	}
}

func TestSmartMembersIsTheFormRule(t *testing.T) {
	yes := &collections.Smart{Unwatched: true}
	for _, tc := range []struct {
		name string
		spec collections.Spec
		want *collections.Smart
	}{
		{"members.smart", collections.Spec{Members: &collections.Members{Smart: yes}}, yes},
		{"recommended.smart with members that say nothing of the form", collections.Spec{
			Members:     &collections.Members{Items: []collections.Member{spirited}},
			Recommended: &collections.Recommended{Smart: yes},
		}, yes},
		{"recommended.smart and no members", collections.Spec{Recommended: &collections.Recommended{Smart: yes}}, yes},
		{"members.smart wins", collections.Spec{
			Members:     &collections.Members{Smart: &collections.Smart{}},
			Recommended: &collections.Recommended{Smart: yes},
		}, &collections.Smart{}},
		{"members only", collections.Spec{Members: &collections.Members{Items: []collections.Member{spirited}}}, nil},
		{"recommended without smart", collections.Spec{Recommended: &collections.Recommended{Everyone: true}}, nil},
		{"nothing", collections.Spec{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.spec.SmartMembers())
		})
	}
}

func TestCompileMembers(t *testing.T) {
	movies, shows := recordedMeta(t, "1"), recordedMeta(t, "2")
	g := []string{"plex://movie/a", "plex://movie/b/edition/Director%27s%20Cut"}
	for _, tc := range []struct {
		name     string
		itemType string
		smart    collections.Smart
		sort     *collections.Sort
		meta     api.SectionMeta
		carry    collections.Carry
		want     string
	}{
		{
			"movies, no sort", "movie",
			collections.Smart{},
			nil, movies,
			collections.Carry{},
			"type=1&guid=plex%3A%2F%2Fmovie%2Fa%2Cplex%3A%2F%2Fmovie%2Fb%2Fedition%2FDirector%2527s%2520Cut",
		},
		{
			"movies, random", "movie",
			collections.Smart{},
			&collections.Sort{Field: "random"}, movies,
			collections.Carry{},
			"type=1&sort=random&guid=plex%3A%2F%2Fmovie%2Fa%2Cplex%3A%2F%2Fmovie%2Fb%2Fedition%2FDirector%2527s%2520Cut",
		},
		{
			"movies, a sort descending", "movie",
			collections.Smart{},
			&collections.Sort{Field: "titleSort", Descending: true}, movies,
			collections.Carry{},
			"type=1&sort=titleSort%3Adesc&guid=plex%3A%2F%2Fmovie%2Fa%2Cplex%3A%2F%2Fmovie%2Fb%2Fedition%2FDirector%2527s%2520Cut",
		},
		{
			"movies, Plex's sort carried", "movie",
			collections.Smart{},
			nil, movies,
			collections.Carry{Sort: "random", Limit: "5"},
			"type=1&sort=random&guid=plex%3A%2F%2Fmovie%2Fa%2Cplex%3A%2F%2Fmovie%2Fb%2Fedition%2FDirector%2527s%2520Cut",
		},
		{
			"movies, unwatched", "movie",
			collections.Smart{Unwatched: true},
			nil, movies,
			collections.Carry{},
			"type=1&unwatched=1&and=1&guid=plex%3A%2F%2Fmovie%2Fa%2Cplex%3A%2F%2Fmovie%2Fb%2Fedition%2FDirector%2527s%2520Cut",
		},
		{
			"shows, unwatched and random", "show",
			collections.Smart{Unwatched: true},
			&collections.Sort{Field: "random"}, shows,
			collections.Carry{},
			"type=2&sort=random&show.unwatchedLeaves=1&and=1&guid=plex%3A%2F%2Fmovie%2Fa%2Cplex%3A%2F%2Fmovie%2Fb%2Fedition%2FDirector%2527s%2520Cut",
		},
		{
			"shows, not unwatched", "show",
			collections.Smart{},
			nil, shows,
			collections.Carry{},
			"type=2&guid=plex%3A%2F%2Fmovie%2Fa%2Cplex%3A%2F%2Fmovie%2Fb%2Fedition%2FDirector%2527s%2520Cut",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := collections.CompileMembers(tc.itemType, g, tc.smart, tc.sort, tc.meta, tc.carry)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestCompileMembersRefuses(t *testing.T) {
	movies, shows := recordedMeta(t, "1"), recordedMeta(t, "2")
	g := []string{"plex://movie/a"}
	for _, tc := range []struct {
		name     string
		itemType string
		guids    []string
		smart    collections.Smart
		sort     *collections.Sort
		meta     api.SectionMeta
		contains string
	}{
		{"no guids", "movie", nil, collections.Smart{}, nil, movies, "no members"},
		{"only empty guids", "movie", []string{"", ""}, collections.Smart{}, nil, movies, "no members"},
		{
			"unwatched is absent from the Meta", "movie", g,
			collections.Smart{Unwatched: true},
			nil,
			api.SectionMeta{Fields: map[string]string{"title": "string"}, Sorts: []string{"random"}},
			"unwatched",
		},
		{
			"unwatched is not a boolean", "movie", g,
			collections.Smart{Unwatched: true},
			nil,
			api.SectionMeta{Fields: map[string]string{"unwatched": "string"}},
			"unwatched",
		},
		{
			"a show takes show.unwatchedLeaves, not an episode's unwatched", "show", g,
			collections.Smart{Unwatched: true},
			nil,
			api.SectionMeta{Fields: map[string]string{"episode.unwatched": "boolean"}},
			"unwatchedLeaves",
		},
		{"a sort the library lacks", "movie", g, collections.Smart{}, &collections.Sort{Field: "nope"}, movies, "sort.field"},
		{"an item type that is none", "album", g, collections.Smart{}, nil, shows, "itemType"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, err := collections.CompileMembers(tc.itemType, tc.guids, tc.smart, tc.sort, tc.meta, collections.Carry{})
			require.ErrorIs(t, err, collections.ErrInvalidRule)
			assert.Contains(t, err.Error(), tc.contains)
			assert.Empty(t, q, "an error is never a query")
		})
	}
}

func TestASmartCollectionOfMembersIsMadeSmartWithItsMembersGUIDs(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1",
		api.Item{RatingKey: "2", GUID: "plex://movie/a"},
		api.Item{RatingKey: "7", GUID: "plex://movie/a/edition/Director%27s%20Cut"},
		api.Item{RatingKey: "3", GUID: "plex://movie/b"},
		api.Item{RatingKey: "4", GUID: "plex://movie/c"})
	s := memberSyncer(f, &guids{m: ghibliGUIDs})

	out := s.Sync(t.Context(), ns, smartGhibli(spirited, totoro, collections.Member{Kind: "Movie", Name: "not-in-clustarr"}), collections.Previous{})
	require.Equal(t, collections.ReasonMembersPending, out.Reason, out.Message)
	posts := f.writesTo("POST /library/collections")
	require.Len(t, posts, 1)
	assert.Equal(t, "1", posts[0].Query.Get("smart"))
	assert.Equal(t, []string{"plex://movie/a", "plex://movie/a/edition/Director%27s%20Cut", "plex://movie/b"}, guidsOf(t, posts[0].Query.Get("uri")), "every edition of a member, no one else")
	assert.Equal(t, 1, out.MissingMembers)
	noWriteNamesNoGUID(t, f)

	// The next pass holds it as it is, and a changed member list changes the filter.
	again := s.Sync(t.Context(), ns, smartGhibli(spirited, totoro, collections.Member{Kind: "Movie", Name: "not-in-clustarr"}), collections.Previous{RatingKey: out.RatingKey})
	assert.Empty(t, again.PutBack, again.Message)
	assert.Len(t, f.allWrites(), 1)
	again = s.Sync(t.Context(), ns, smartGhibli(spirited, kiki), collections.Previous{RatingKey: out.RatingKey})
	assert.Equal(t, []string{"filter"}, again.PutBack)
	puts := f.writesTo("PUT /library/collections/" + out.RatingKey + "/items")
	require.Len(t, puts, 1)
	assert.Equal(t, []string{"plex://movie/a", "plex://movie/a/edition/Director%27s%20Cut", "plex://movie/c"}, guidsOf(t, puts[0].Query.Get("uri")))
	noWriteNamesNoGUID(t, f)
}

func TestARecommendedSpecWithSmartAndNormalLookingMembersIsMadeSmart(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"})
	spec := ghibli(spirited)
	spec.Recommended = &collections.Recommended{Smart: &collections.Smart{}}
	out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, spec, collections.Previous{})
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	posts := f.writesTo("POST /library/collections")
	require.Len(t, posts, 1)
	assert.Equal(t, "1", posts[0].Query.Get("smart"), "never a normal collection under a title another may hold")
	assert.True(t, f.col(out.RatingKey).Smart)
}

func TestTheUnwatchedFilterIsWrittenAndHeld(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"}, api.Item{RatingKey: "3", GUID: "plex://movie/b"})
	spec := smartGhibli(spirited, totoro)
	spec.Members.Smart.Unwatched = true
	spec.Sort = &collections.Sort{Field: "random"}
	s := memberSyncer(f, &guids{m: ghibliGUIDs})

	out := s.Sync(t.Context(), ns, spec, collections.Previous{})
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	assert.Contains(t, out.Content, "sort=random&unwatched=1&and=1&guid=plex://movie/a,plex://movie/b")

	// Plex may keep the guids in an order of its own: that is not drift.
	f.col(out.RatingKey).Content = strings.Replace(f.col(out.RatingKey).Content, "plex%3A%2F%2Fmovie%2Fa%2Cplex%3A%2F%2Fmovie%2Fb", "plex%3A%2F%2Fmovie%2Fb%2Cplex%3A%2F%2Fmovie%2Fa", 1)
	n := len(f.allWrites())
	again := s.Sync(t.Context(), ns, spec, collections.Previous{RatingKey: out.RatingKey})
	assert.Empty(t, again.PutBack, again.Message)
	assert.Len(t, f.allWrites(), n)

	// The switch off is put back.
	spec.Members.Smart.Unwatched = false
	again = s.Sync(t.Context(), ns, spec, collections.Previous{RatingKey: out.RatingKey})
	assert.Equal(t, []string{"filter"}, again.PutBack)
	assert.NotContains(t, f.col(out.RatingKey).Content, "unwatched")
}

func TestAnUnwatchedFilterOfAShowLibraryUsesUnwatchedLeaves(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("2", "2", api.Item{RatingKey: "20", GUID: "plex://show/a"})
	bebop := collections.Member{Kind: "Series", Name: "cowboy-bebop"}
	spec := collections.Spec{
		Library: "Clustarr TV", Title: "Recommended TV", ItemType: "show",
		Members: &collections.Members{Items: []collections.Member{bebop}, Smart: &collections.Smart{Unwatched: true}},
	}
	out := memberSyncer(f, &guids{m: map[collections.Member]string{bebop: "plex://show/a"}}).Sync(t.Context(), ns, spec, collections.Previous{})
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	assert.Contains(t, out.Content, "type=2&show.unwatchedLeaves=1&and=1&guid=plex://show/a")
}

func TestAFormChangeDeletesTheNormalCollectionAndMakesASmartOne(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"})
	s := memberSyncer(f, &guids{m: ghibliGUIDs})
	normal := s.Sync(t.Context(), ns, ghibli(spirited), collections.Previous{})
	require.Equal(t, collections.ReasonCreated, normal.Reason, normal.Message)
	require.False(t, f.col(normal.RatingKey).Smart)

	prev := collections.Previous{RatingKey: normal.RatingKey, Poster: &collections.ImageState{URL: "https://x/p.png"}, Labels: []string{"old"}}
	out := s.Sync(t.Context(), ns, smartGhibli(spirited), prev)
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	assert.Equal(t, collections.ActionCreated, out.Action)
	assert.NotEqual(t, normal.RatingKey, out.RatingKey, "the status's ratingKey moves")
	assert.Contains(t, out.Message, normal.RatingKey, "it names the collection it deleted")
	assert.Nil(t, f.col(normal.RatingKey), "the normal collection is gone")
	assert.True(t, f.col(out.RatingKey).Smart)
	assert.Nil(t, out.Poster, "what was uploaded to the deleted one went with it")
	assert.Len(t, f.writesTo("DELETE /library/collections/"+normal.RatingKey), 1)
	noWriteNamesNoGUID(t, f)
}

func TestAFormChangeNeverMakesANormalCollectionOfASmartSpec(t *testing.T) {
	// The dangerous mistake: under a title another collection holds, a
	// normal collection is that one's member list. Every way a smart-of-
	// members spec reaches Plex makes a smart one.
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"}, api.Item{RatingKey: "3", GUID: "plex://movie/b"})
	// Another person's collection of the title, normal, held by another resource.
	other := f.add(fakeCollection{Section: "1", Title: "Studio Ghibli Essentials", Subtype: "movie", Children: []string{"3"}, ChildCount: 1})
	// A metadata agent's, too.
	f.add(fakeCollection{Section: "1", Title: "Studio Ghibli Essentials", Subtype: "movie", Smart: true, GUID: "tv.plex.agents.movie://x"})
	s := memberSyncer(f, &guids{m: ghibliGUIDs})

	for name, spec := range map[string]collections.Spec{
		"members.smart": smartGhibli(spirited),
		"recommended.smart": func() collections.Spec {
			sp := ghibli(spirited)
			sp.Recommended = &collections.Recommended{Smart: &collections.Smart{}}
			return sp
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			before := len(f.allWrites())
			out := s.Sync(t.Context(), ns, spec, collections.Previous{HeldByOthers: map[string]string{other: "someone-else"}})
			require.Equal(t, collections.ReasonCreated, out.Reason, "a collection of the title beside it is no refusal: "+out.Message)
			for _, w := range f.allWrites()[before:] {
				if w.Method == "POST" && w.Path == "/library/collections" {
					assert.Equal(t, "1", w.Query.Get("smart"), "smart")
				}
			}
			assert.True(t, f.col(out.RatingKey).Smart)
			assert.Equal(t, []string{"3"}, f.col(other).Children, "the other's members are untouched")
		})
	}
}

func TestANormalSpecOfASharedTitleStillRefusesASmartCollectionOfTheTitle(t *testing.T) {
	// Normal, filter and TMDB behaviour is unchanged: a normal spec whose
	// title a smart collection holds is the existing NotSmart refusal.
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"})
	f.add(fakeCollection{Section: "1", Title: "Studio Ghibli Essentials", Subtype: "movie", Smart: true, Content: "x?type=1&guid=plex%3A%2F%2Fmovie%2Fz"})
	out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, ghibli(spirited), collections.Previous{})
	assert.Equal(t, collections.ReasonNotSmart, out.Reason, out.Message)
	assert.Empty(t, f.allWrites())
}

func TestASmartCollectionWithNoMemberInPlexIsNeverWrittenAsAFilter(t *testing.T) {
	// A filter of no members would match the whole library.
	empty := func() collections.Spec {
		s := ghibli()
		s.Recommended = &collections.Recommended{Smart: &collections.Smart{}}
		return s
	}
	for name, tc := range map[string]struct {
		spec    collections.Spec
		inPlex  []api.Item
		message string
	}{
		"members Plex does not hold": {smartGhibli(spirited, totoro), []api.Item{{RatingKey: "9", GUID: "plex://movie/zzz"}}, "none of its 2 members"},
		"no members listed":          {empty(), []api.Item{{RatingKey: "9", GUID: "plex://movie/zzz"}}, "none of its 0 members"},
		"members of no GUID":         {smartGhibli(collections.Member{Kind: "Movie", Name: "unknown"}), []api.Item{{RatingKey: "9", GUID: "plex://movie/zzz"}}, "none of its 1 members"},
		"an empty library":           {smartGhibli(spirited), nil, "none of its 1 members"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakePMS(t)
			f.setItems("1", "1", tc.inPlex...)
			s := memberSyncer(f, &guids{m: ghibliGUIDs})

			// Nothing recorded: nothing is created.
			out := s.Sync(t.Context(), ns, tc.spec, collections.Previous{})
			assert.Equal(t, collections.ReasonWaiting, out.Reason, out.Message)
			assert.Contains(t, out.Message, tc.message)
			assert.Empty(t, out.RatingKey)
			assert.Empty(t, f.allWrites(), "no collection is created, no filter written")

			// A recorded smart collection is deleted, and its key forgotten.
			rk := f.add(fakeCollection{Section: "1", Title: "Studio Ghibli Essentials", Subtype: "movie", Smart: true, Content: "x?type=1&guid=plex%3A%2F%2Fmovie%2Fa"})
			out = s.Sync(t.Context(), ns, tc.spec, collections.Previous{RatingKey: rk, Adopted: true, Labels: []string{"l"}})
			assert.Equal(t, collections.ReasonWaiting, out.Reason, out.Message)
			assert.Empty(t, out.RatingKey)
			assert.False(t, out.Adopted)
			assert.Empty(t, out.Labels)
			assert.Nil(t, f.col(rk), "deleted")
			assert.Len(t, f.allWrites(), 1)
			assert.Equal(t, "DELETE", f.allWrites()[0].Method)
			noWriteNamesNoGUID(t, f)

			// Once a member is in Plex it is made.
			f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"})
			spec := tc.spec
			if spec.Members == nil || len(spec.Members.Items) == 0 {
				return
			}
			out = s.Sync(t.Context(), ns, smartGhibli(spirited), collections.Previous{})
			assert.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
			noWriteNamesNoGUID(t, f)
		})
	}
}

func TestACollectionAnotherResourceHoldsIsNotDeletedByAnEmptySmartOne(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1")
	rk := f.add(fakeCollection{Section: "1", Title: "x", Subtype: "movie", Smart: true})
	out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, smartGhibli(spirited), collections.Previous{RatingKey: rk, HeldByOthers: map[string]string{rk: "older"}})
	assert.Equal(t, collections.ReasonWaiting, out.Reason, out.Message)
	assert.NotNil(t, f.col(rk))
	assert.Empty(t, f.allWrites())
}

func TestAClustarrThatCannotBeReadDeletesNoSmartCollection(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"})
	rk := f.add(fakeCollection{Section: "1", Title: "Studio Ghibli Essentials", Subtype: "movie", Smart: true, Content: "x?type=1&guid=plex%3A%2F%2Fmovie%2Fa"})
	out := memberSyncer(f, &guids{err: assert.AnError}).Sync(t.Context(), ns, smartGhibli(spirited), collections.Previous{RatingKey: rk})
	assert.Equal(t, collections.ReasonPlexUnavailable, out.Reason, out.Message)
	assert.NotNil(t, f.col(rk))
	assert.Equal(t, rk, out.RatingKey)
	assert.Empty(t, f.allWrites())
}

func TestADeclarationForEveryoneIsNeverACollectionInPlex(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"})
	spec := smartGhibli(spirited)
	spec.Recommended = &collections.Recommended{Everyone: true, Smart: &collections.Smart{}}
	out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, spec, collections.Previous{})
	assert.Equal(t, collections.ReasonWaiting, out.Reason, out.Message)
	assert.Empty(t, f.allWrites())
}

func TestASmartCollectionIsAdoptedByItsLabelsOrMadeOrConflicts(t *testing.T) {
	member := func(labels ...string) fakeCollection {
		return fakeCollection{Section: "1", Title: "Studio Ghibli Essentials", Subtype: "movie", Smart: true, Content: "x?type=1&guid=plex%3A%2F%2Fmovie%2Fz", Labels: labels}
	}
	spec := func() collections.Spec {
		s := smartGhibli(spirited)
		s.Labels = []string{"clustarr-rec-7"}
		return s
	}
	items := api.Item{RatingKey: "2", GUID: "plex://movie/a"}

	t.Run("one carries the label: adopted, its filter put right", func(t *testing.T) {
		f := newFakePMS(t)
		f.setItems("1", "1", items)
		f.add(member("Clustarr-Rec-8"))
		mine := f.add(member("Clustarr-Rec-7", "by-hand"))
		out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, spec(), collections.Previous{})
		assert.Equal(t, collections.ReasonAdopted, out.Reason, out.Message)
		assert.Equal(t, mine, out.RatingKey)
		assert.Equal(t, []string{"plex://movie/a"}, guidsOf(t, f.col(mine).Content))
	})
	t.Run("none carries it: a new one is made beside them", func(t *testing.T) {
		f := newFakePMS(t)
		f.setItems("1", "1", items)
		other := f.add(member("clustarr-rec-8"))
		out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, spec(), collections.Previous{})
		assert.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
		assert.NotEqual(t, other, out.RatingKey)
		assert.NotNil(t, f.col(other))
	})
	t.Run("two carry it: a conflict, nothing written", func(t *testing.T) {
		f := newFakePMS(t)
		f.setItems("1", "1", items)
		f.add(member("clustarr-rec-7"))
		f.add(member("clustarr-rec-7"))
		out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, spec(), collections.Previous{})
		assert.Equal(t, collections.ReasonConflict, out.Reason, out.Message)
		assert.Empty(t, f.allWrites())
	})
	t.Run("one another resource holds is skipped", func(t *testing.T) {
		f := newFakePMS(t)
		f.setItems("1", "1", items)
		held := f.add(member("clustarr-rec-7"))
		out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, spec(), collections.Previous{HeldByOthers: map[string]string{held: "older"}})
		assert.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
		assert.NotEqual(t, held, out.RatingKey)
	})
	t.Run("a spec with no label adopts none", func(t *testing.T) {
		f := newFakePMS(t)
		f.setItems("1", "1", items)
		f.add(member("clustarr-rec-7"))
		out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, smartGhibli(spirited), collections.Previous{})
		assert.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	})
}

func res(name string, age time.Duration, spec map[string]any) *unstructured.Unstructured {
	base := map[string]any{"library": "Clustarr Movies", "title": "Recommended Movies", "itemType": "movie"}
	for k, v := range spec {
		base[k] = v
	}
	return plexCollection(name, time.Now().Add(-age), base)
}

func TestFirstHolderOfASharedTitle(t *testing.T) {
	members := map[string]any{"items": []any{map[string]any{"kind": "Movie", "name": "a"}}}
	smartMembers := map[string]any{"items": members["items"], "smart": map[string]any{}}
	smartRec := map[string]any{"smart": map[string]any{"unwatched": true}}
	everyone := map[string]any{"everyone": true}
	everyoneSmart := map[string]any{"everyone": true, "smart": map[string]any{}}
	holder := func(u *unstructured.Unstructured, all ...*unstructured.Unstructured) string {
		spec, err := collections.SpecOf(u)
		require.NoError(t, err)
		return collections.FirstHolder(u, spec, append(all, u))
	}
	for _, tc := range []struct {
		name  string
		older *unstructured.Unstructured
		newer *unstructured.Unstructured
		want  string
	}{
		{"two smart collections of members", res("a", 2*time.Hour, map[string]any{"members": smartMembers}), res("b", time.Hour, map[string]any{"members": smartMembers}), ""},
		{"two recommended smart ones", res("a", 2*time.Hour, map[string]any{"recommended": smartRec}), res("b", time.Hour, map[string]any{"recommended": smartRec}), ""},
		{"smart by members and by recommended", res("a", 2*time.Hour, map[string]any{"members": smartMembers}), res("b", time.Hour, map[string]any{"recommended": smartRec, "members": members}), ""},
		{"a declaration for everyone, not smart, and a person's smart one", res("all", 2*time.Hour, map[string]any{"recommended": everyone}), res("p", time.Hour, map[string]any{"recommended": smartRec, "members": members}), ""},
		{"a declaration for everyone, not smart, and a normal one", res("all", 2*time.Hour, map[string]any{"recommended": everyone}), res("p", time.Hour, map[string]any{"members": members}), ""},
		{"a declaration for everyone, smart, and a smart one", res("all", 2*time.Hour, map[string]any{"recommended": everyoneSmart}), res("p", time.Hour, map[string]any{"members": smartMembers}), ""},
		{"two normal collections of one title still conflict", res("a", 2*time.Hour, map[string]any{"members": members}), res("b", time.Hour, map[string]any{"members": members}), "a"},
		{"a smart one against an older normal one still conflicts", res("a", 2*time.Hour, map[string]any{"members": members}), res("b", time.Hour, map[string]any{"members": smartMembers}), "a"},
		{"a normal one against an older smart one still conflicts", res("a", 2*time.Hour, map[string]any{"members": smartMembers}), res("b", time.Hour, map[string]any{"members": members}), "a"},
		{"a recommended spec that is not smart, twice", res("a", 2*time.Hour, map[string]any{"recommended": map[string]any{}}), res("b", time.Hour, map[string]any{"recommended": map[string]any{}}), "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, holder(tc.newer, tc.older))
		})
	}
}

// The controller over two people's collections of one title, with an older
// declaration for everyone of the same title: each person's is made as its
// own smart collection with its own GUIDs, none is a Conflict.
func TestPeoplesSmartCollectionsOfOneTitleAreEachMade(t *testing.T) {
	member := func(name string) map[string]any { return map[string]any{"kind": "Movie", "name": name} }
	person := func(name string, age time.Duration, labels string, items ...string) *unstructured.Unstructured {
		var list []any
		for _, i := range items {
			list = append(list, member(i))
		}
		return res(name, age, map[string]any{
			"members":     map[string]any{"items": list, "smart": map[string]any{}},
			"recommended": map[string]any{"smart": map[string]any{}},
			"labels":      []any{labels},
		})
	}
	h := newHarness(t, true,
		res("everyone", 3*time.Hour, map[string]any{"recommended": map[string]any{"everyone": true, "smart": map[string]any{}}}),
		person("ann", 2*time.Hour, "rec-ann", "m1", "m2"),
		person("bob", time.Hour, "rec-bob", "m3"),
		movie("m1", "u1", "a"), movie("m2", "u2", "b"), movie("m3", "u3", "c"))
	h.f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"}, api.Item{RatingKey: "3", GUID: "plex://movie/b"}, api.Item{RatingKey: "4", GUID: "plex://movie/c"})
	h.run(t)

	ready := func(name string) bool {
		s := h.sentStatus(t, name)
		return s != nil && s["ratingKey"] != nil
	}
	require.Eventually(t, func() bool { return ready("ann") && ready("bob") }, 5*time.Second, 10*time.Millisecond)
	ann, bob := h.sentStatus(t, "ann"), h.sentStatus(t, "bob")
	assert.NotEqual(t, ann["ratingKey"], bob["ratingKey"], "two collections of one title")
	assert.Equal(t, []string{"plex://movie/a", "plex://movie/b"}, guidsOf(t, h.f.col(ann["ratingKey"].(string)).Content))
	assert.Equal(t, []string{"plex://movie/c"}, guidsOf(t, h.f.col(bob["ratingKey"].(string)).Content))
	for _, name := range []string{"ann", "bob"} {
		s := h.sentStatus(t, name)
		assert.NotEqual(t, "Conflict", s["conditions"].([]any)[0].(map[string]any)["reason"], name)
	}
	assert.Nil(t, h.sentStatus(t, "everyone")["ratingKey"], "a declaration for everyone is no collection")
	noWriteNamesNoGUID(t, h.f)
}

func TestTheWayBackFromASmartCollectionDeletesItAndMakesANormalOne(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"}, api.Item{RatingKey: "3", GUID: "plex://movie/b"})
	s := memberSyncer(f, &guids{m: ghibliGUIDs})
	smart := s.Sync(t.Context(), ns, smartGhibli(spirited, totoro), collections.Previous{})
	require.Equal(t, collections.ReasonCreated, smart.Reason, smart.Message)
	require.True(t, f.col(smart.RatingKey).Smart)

	prev := collections.Previous{RatingKey: smart.RatingKey, Adopted: true, Poster: &collections.ImageState{URL: "https://x/p.png"}, Labels: []string{"old"}}
	out := s.Sync(t.Context(), ns, ghibli(spirited, totoro), prev)
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	assert.NotEqual(t, smart.RatingKey, out.RatingKey, "the status's ratingKey moves")
	assert.Contains(t, out.Message, smart.RatingKey, "the message names the deleted key")
	assert.Nil(t, f.col(smart.RatingKey), "the smart collection is gone")
	made := f.col(out.RatingKey)
	assert.False(t, made.Smart, "a normal collection")
	assert.Equal(t, []string{"2", "3"}, made.Children, "of the members")
	assert.False(t, out.Adopted)
	assert.Nil(t, out.Poster)
	assert.Empty(t, out.Labels)
}

func TestTheWayBackLeavesEveryOtherNotSmartRefusalAlone(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"})
	s := memberSyncer(f, &guids{m: ghibliGUIDs})

	// A filter spec whose recorded collection is a normal one.
	normal := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Children: []string{"2"}, ChildCount: 1})
	out := s.Sync(t.Context(), ns, up(), collections.Previous{RatingKey: normal})
	assert.Equal(t, collections.ReasonNotSmart, out.Reason, out.Message)
	assert.NotNil(t, f.col(normal))

	// A same-title smart collection that is not the recorded one.
	other := f.add(fakeCollection{Section: "1", Title: "Studio Ghibli Essentials", Subtype: "movie", Smart: true, Content: "x?type=1&guid=plex%3A%2F%2Fmovie%2Fz"})
	out = s.Sync(t.Context(), ns, ghibli(spirited), collections.Previous{})
	assert.Equal(t, collections.ReasonNotSmart, out.Reason, out.Message)
	assert.NotNil(t, f.col(other))

	// A recorded smart collection stays when a normal rule refuses the spec.
	mine := f.add(fakeCollection{Section: "1", Title: "Studio Ghibli Essentials", Subtype: "movie", Smart: true, Content: "x?type=1&guid=plex%3A%2F%2Fmovie%2Fa"})
	out = s.Sync(t.Context(), ns, ghibli(spirited), collections.Previous{RatingKey: mine})
	assert.Equal(t, collections.ReasonNotSmart, out.Reason, out.Message)
	assert.NotNil(t, f.col(mine), "deleted only when a collection can be made in its place")
	assert.Equal(t, mine, out.RatingKey)

	// A recorded smart collection another resource holds is never deleted.
	out = s.Sync(t.Context(), ns, ghibli(spirited), collections.Previous{RatingKey: other, HeldByOthers: map[string]string{other: "older"}})
	assert.NotNil(t, f.col(other))
	assert.NotEmpty(t, out.Reason)
	assert.Empty(t, f.writesTo("DELETE"))
}

// A sync reads the collection the resource recorded once, whatever its
// form: the read that tells a collection of members that stood as a smart
// one (the way back) is the read that finds it, and one gone from Plex is
// asked for once before the title is looked for. (The way back read every
// normal collection of members a second time at every sync.)
func TestASyncReadsTheRecordedCollectionOnce(t *testing.T) {
	for name, spec := range map[string]collections.Spec{
		"a normal collection of members": ghibli(spirited, totoro),
		"a smart collection of members":  smartGhibli(spirited, totoro),
		"a filter's collection":          up(),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakePMS(t)
			f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"}, api.Item{RatingKey: "3", GUID: "plex://movie/b"})
			s := memberSyncer(f, &guids{m: ghibliGUIDs})
			made := s.Sync(t.Context(), ns, spec, collections.Previous{})
			require.Equal(t, collections.ReasonCreated, made.Reason, made.Message)
			prev := collections.Previous{RatingKey: made.RatingKey}
			path := "/library/metadata/" + made.RatingKey

			// Plex holds what the resource states: one read, and no write.
			reads, writes := f.got(path), len(f.allWrites())
			out := s.Sync(t.Context(), ns, spec, prev)
			require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
			require.Equal(t, made.RatingKey, out.RatingKey)
			require.Len(t, f.allWrites(), writes)
			assert.Equal(t, reads+1, f.got(path))

			// Deleted in Plex Web: asked for once, and made again.
			f.mu.Lock()
			delete(f.cols, made.RatingKey)
			f.mu.Unlock()
			reads = f.got(path)
			out = s.Sync(t.Context(), ns, spec, prev)
			require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
			assert.NotEqual(t, made.RatingKey, out.RatingKey)
			assert.Equal(t, reads+1, f.got(path))
		})
	}
}

// Two children of a declaration whose title takes {name} back are two
// normal resources of one title: the older is reformed, and the newer is a
// Conflict that leaves its smart collection alone, so nothing normal is
// ever made under a title another holds.
func TestTwoChildrenTurnedNormalUnderOneTitleAreOneReformedAndOneConflict(t *testing.T) {
	child := func(name string, age time.Duration, item string, rk string) *unstructured.Unstructured {
		u := res(name, age, map[string]any{
			"members": map[string]any{"items": []any{map[string]any{"kind": "Movie", "name": item}}},
		})
		return withStatus(u, map[string]any{"ratingKey": rk})
	}
	// The smart collections the two children recorded are the fake's first two.
	const rkA, rkB = "9001", "9002"
	h := newHarness(t, true, child("a", 2*time.Hour, "m1", rkA), child("b", time.Hour, "m2", rkB), movie("m1", "u1", "a"), movie("m2", "u2", "b"))
	smartContent := func(g string) string { return "x?type=1&guid=" + url.QueryEscape(g) }
	require.Equal(t, rkA, h.f.add(fakeCollection{Section: "1", Title: "Recommended Movies", Subtype: "movie", Smart: true, Content: smartContent("plex://movie/a")}))
	require.Equal(t, rkB, h.f.add(fakeCollection{Section: "1", Title: "Recommended Movies", Subtype: "movie", Smart: true, Content: smartContent("plex://movie/b")}))
	h.f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"}, api.Item{RatingKey: "3", GUID: "plex://movie/b"})
	h.run(t)

	require.Eventually(t, func() bool {
		a, b := h.sentStatus(t, "a"), h.sentStatus(t, "b")
		return a != nil && b != nil && a["ratingKey"] != nil && a["ratingKey"] != rkA && b["conditions"] != nil
	}, 5*time.Second, 10*time.Millisecond, "a: %v b: %v", h.sentStatus(t, "a"), h.sentStatus(t, "b"))
	a, b := h.sentStatus(t, "a"), h.sentStatus(t, "b")
	assert.Nil(t, h.f.col(rkA), "the older one's smart collection is deleted")
	assert.False(t, h.f.col(a["ratingKey"].(string)).Smart, "and a normal one made")
	assert.Equal(t, "Conflict", b["conditions"].([]any)[0].(map[string]any)["reason"])
	assert.Equal(t, rkB, b["ratingKey"], "the newer keeps what it recorded")
	assert.NotNil(t, h.f.col(rkB), "its smart collection is left alone")
	assert.True(t, h.f.col(rkB).Smart)
}

func TestAWithdrawnCollectionReadsAsWithdrawnInItsStatus(t *testing.T) {
	r := res("p", time.Hour, map[string]any{
		"members": map[string]any{"items": []any{map[string]any{"kind": "Movie", "name": "m1"}}, "smart": map[string]any{}},
	})
	withStatus(r, map[string]any{"ratingKey": "9001", "content": "library/sections/1/all?type=1&guid=x", "itemCount": int64(5)})
	h := newHarness(t, true, r, movie("m1", "u1", "a"))
	rk := h.f.add(fakeCollection{Section: "1", Title: "Recommended Movies", Subtype: "movie", Smart: true, Content: "x?type=1&guid=plex%3A%2F%2Fmovie%2Fa"})
	require.NoError(t, unstructured.SetNestedField(r.Object, rk, "status", "ratingKey"))
	_, err := h.dyn.Resource(collections.GVR).Namespace(ns).Update(t.Context(), r, metav1.UpdateOptions{})
	require.NoError(t, err)
	h.f.setItems("1", "1") // the library holds none of its members
	h.run(t)

	require.Eventually(t, func() bool {
		s := h.sentStatus(t, "p")
		return s != nil && s["conditions"] != nil
	}, 5*time.Second, 10*time.Millisecond)
	s := h.sentStatus(t, "p")
	assert.Equal(t, "Waiting", s["conditions"].([]any)[0].(map[string]any)["reason"])
	for _, k := range []string{"ratingKey", "content", "itemCount", "adopted"} {
		assert.NotContains(t, s, k, "a withdrawn collection holds no %s", k)
	}
	assert.Nil(t, h.f.col(rk))
}
