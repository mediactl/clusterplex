package plexpush_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/mediactl/clusterplex/pkg/clustarrobj"
	"github.com/mediactl/clusterplex/pkg/plexproject"
	"github.com/mediactl/clusterplex/pkg/plexpush"
	"github.com/mediactl/clusterplex/pkg/plexseed"
)

var added = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func meta(name, uid string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Namespace: "media", Name: name, UID: types.UID(uid), CreationTimestamp: metav1.NewTime(added)}
}

// The cutover rewrites nothing: a document built from what the projection
// resolves for a file today converts back into the same chain, so the
// chain's stamp (plexproject.Item.Key) on every row stays as it is and a
// posted file whose probe did not change keeps its streams. Held against
// plexproject.ResolveCovered, which reads clustarr's resources, for a movie
// with an edition and a Plex id, and for a file holding two episodes.
func TestADocumentConvertsToTheChainTheWatcherResolves(t *testing.T) {
	movie := &clustarrobj.Object{ObjectMeta: meta("heat", "uid-heat"), Kind: "Movie",
		PlexID: "5d776825880197001ec9038f", Title: "The Heat", Year: 1995, OriginalLanguage: "en",
		Keywords: []string{"heist"}, Tags: []string{"criterion"}}
	series := &clustarrobj.Object{ObjectMeta: meta("show", "uid-show"), Kind: "Series", Title: "A Show", Year: 2010, OriginalLanguage: "ja",
		PlexSeasons: []clustarrobj.PlexSeason{{Number: 1, ID: "5d9c086c46115600200aa2fe"}}}
	ep1 := &clustarrobj.Object{ObjectMeta: meta("s01e01", "uid-e1"), Kind: "Episode", SeriesRef: "show", SeasonNumber: 1, EpisodeNumber: 1, PlexID: "5d9c0874e9d5a1001f4ff2b1", Title: "Pilot"}
	ep2 := &clustarrobj.Object{ObjectMeta: meta("s01e02", "uid-e2"), Kind: "Episode", SeriesRef: "show", SeasonNumber: 1, EpisodeNumber: 2}
	look := func(gvr schema.GroupVersionResource, _, name string) (*clustarrobj.Object, bool) {
		for _, o := range []*clustarrobj.Object{movie, series, ep1, ep2} {
			kind := map[string]string{"movies": "Movie", "series": "Series", "episodes": "Episode"}[gvr.Resource]
			if o.Kind == kind && o.Name == name {
				return o, true
			}
		}
		return nil, false
	}
	// document spells what the projection resolved as a pusher would post
	// it: each node's guid without its edition, which the node carries.
	document := func(covered []plexproject.Covered) []plexpush.FileItem {
		var items []plexpush.FileItem
		for _, cv := range covered {
			require.True(t, cv.OK)
			it := plexpush.FileItem{Key: cv.Episode, OriginalLanguage: cv.Item.OriginalLanguage}
			for _, n := range cv.Item.Chain {
				typ := map[plexproject.ItemType]string{1: "movie", 2: "show", 3: "season", 4: "episode"}[n.Type]
				it.Chain = append(it.Chain, plexpush.Node{
					Type: typ, ID: n.UID, GUID: plexproject.BaseGUID(n.GUID), PriorGUID: plexproject.BaseGUID(n.PriorGUID),
					Edition: n.Edition, Title: n.Title, Year: n.Year, Index: n.Index, AddedAt: n.AddedAt, Labels: n.Labels,
				})
			}
			items = append(items, it)
		}
		return items
	}

	for name, file := range map[string]*clustarrobj.Object{
		"a movie's edition": {ObjectMeta: meta("f1", "uid-f1"), Kind: "MediaFile", Path: "/data/media/movies/Heat (1995)/Heat.mkv",
			MediaKind: "movie", MediaName: "heat", Edition: "Director's Cut"},
		"a file holding two episodes": {ObjectMeta: meta("f2", "uid-f2"), Kind: "MediaFile", Path: "/data/media/tv/Show/S01E01-E02.mkv",
			MediaKind: "episode", MediaName: "s01e01", MediaKeys: []string{"s01e01", "s01e02"}},
	} {
		t.Run(name, func(t *testing.T) {
			covered := plexproject.ResolveCovered(file, look)
			doc := plexpush.File{Version: "v1", Path: file.Path, SizeBytes: 42, ProbeHash: "ph",
				MediaInfo: &plexseed.Probe{Container: "mkv", RuntimeMillis: 1000}, Items: document(covered)}
			// As it travels.
			wire, err := json.Marshal(doc)
			require.NoError(t, err)
			var posted plexpush.File
			require.NoError(t, json.Unmarshal(wire, &posted))

			changes, err := posted.Changes(string(file.UID), "/media/mapped.mkv")
			require.NoError(t, err)
			require.Len(t, changes, len(covered))
			for i, cv := range covered {
				c := changes[i]
				require.Equal(t, cv.UID(string(file.UID)), c.UID, "the stamp its row carries today")
				require.Equal(t, cv.Item.Chain, c.Item.Chain)
				require.Equal(t, cv.Item.Key(), c.Item.Key(), "the chain's stamp is unchanged")
				require.Equal(t, cv.Item.OriginalLanguage, c.Input.OriginalLanguage)
				require.Equal(t, "v1", c.SeedKey)
				require.Equal(t, "/media/mapped.mkv", c.PlexPath)
				require.Equal(t, "/media/mapped.mkv", c.Input.Path)
				require.Equal(t, "ph", c.Input.ProbeHash)
				require.Equal(t, int64(42), c.Input.SizeBytes)
			}
			require.Equal(t, plexproject.CoveredUIDs(string(file.UID), file.MediaName, file.MediaKeys), plexpush.UIDs(string(file.UID), posted.Keys()))
		})
	}
}

func movieNode() plexpush.Node {
	return plexpush.Node{Type: "movie", ID: "m1", GUID: "plex://movie/5d77", Title: "Heat"}
}

func episodeChain() []plexpush.Node {
	return []plexpush.Node{
		{Type: "show", ID: "s1", GUID: "x://show/s1", Title: "Show"},
		{Type: "season", ID: "s1-s01", GUID: "x://season/s1-s01", Title: "Season 1", Index: 1},
		{Type: "episode", ID: "e1", GUID: "x://episode/e1", Title: "Pilot", Index: 1},
	}
}

// A document that cannot be applied says what is wrong with it.
func TestAnInvalidDocumentSaysWhy(t *testing.T) {
	ok := plexpush.File{Version: "v", Path: "/p", Items: []plexpush.FileItem{{Chain: []plexpush.Node{movieNode()}}}}
	with := func(edit func(*plexpush.File)) plexpush.File {
		b, _ := json.Marshal(ok)
		var f plexpush.File
		_ = json.Unmarshal(b, &f)
		edit(&f)
		return f
	}
	for name, tc := range map[string]struct {
		id   string
		file plexpush.File
		says string
	}{
		"an id with a wildcard":      {"a%b", ok, "not a file id"},
		"an id with the joiner":      {"a#b", ok, "not a file id"},
		"no version":                 {"f1", with(func(f *plexpush.File) { f.Version = "" }), "no version"},
		"no path":                    {"f1", with(func(f *plexpush.File) { f.Path = "" }), "no path"},
		"no item":                    {"f1", with(func(f *plexpush.File) { f.Items = nil }), "on no item"},
		"a key on the first":         {"f1", with(func(f *plexpush.File) { f.Items[0].Key = "e1" }), "first item carries a key"},
		"no key on the second":       {"f1", with(func(f *plexpush.File) { f.Items = append(f.Items, f.Items[0]) }), "no usable key"},
		"a season alone":             {"f1", with(func(f *plexpush.File) { f.Items[0].Chain[0].Type = "season" }), "a chain is a movie"},
		"a show without its episode": {"f1", with(func(f *plexpush.File) { f.Items[0].Chain = episodeChain()[:2] }), "a chain is a movie"},
		"no guid":                    {"f1", with(func(f *plexpush.File) { f.Items[0].Chain[0].GUID = "heat" }), "not a guid"},
		"an edition in the guid":     {"f1", with(func(f *plexpush.File) { f.Items[0].Chain[0].GUID = "plex://movie/5d77/edition/Cut" }), "not a guid"},
		"no title":                   {"f1", with(func(f *plexpush.File) { f.Items[0].Chain[0].Title = "" }), "no title"},
		"no node id":                 {"f1", with(func(f *plexpush.File) { f.Items[0].Chain[0].ID = "" }), "no id"},
		"an episode's edition": {"f1", with(func(f *plexpush.File) {
			f.Items[0].Chain = episodeChain()
			f.Items[0].Chain[2].Edition = "Cut"
		}), "only a movie"},
		"a season's labels": {"f1", with(func(f *plexpush.File) {
			f.Items[0].Chain = episodeChain()
			f.Items[0].Chain[1].Labels = []string{"x"}
		}), "carries labels"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tc.file.Changes(tc.id, "/media/p")
			require.ErrorIs(t, err, plexpush.ErrInvalid)
			require.ErrorContains(t, err, tc.says)
		})
	}
	_, err := ok.Changes("f1", "/media/p")
	require.NoError(t, err)
}

// Items tell their ratings together or not at all, and only a movie or a
// show has any; a sync names each file once by an id the projection can
// look for.
func TestItemsAndSyncsAreChecked(t *testing.T) {
	r := func(v float64) *float64 { return &v }
	item := plexpush.Item{Type: "movie", GUIDs: []string{"plex://movie/5d77"}}
	_, rated := item.Rated()
	require.False(t, rated, "neither rating: not told")
	item.AudienceRating = r(8.34)
	got, rated := item.Rated()
	require.True(t, rated)
	require.Equal(t, plexproject.Rating{Audience: 83}, got, "the one it lacks is none")
	require.NoError(t, plexpush.Items{Items: []plexpush.Item{item, {Type: "episode", GUIDs: []string{"x://episode/e1"}, Refresh: true}}}.Validate())

	for says, d := range map[string]plexpush.Items{
		"type":            {Items: []plexpush.Item{{Type: "album", GUIDs: []string{"x://a/b"}}}},
		"0 guids":         {Items: []plexpush.Item{{Type: "movie"}}},
		"not a guid":      {Items: []plexpush.Item{{Type: "movie", GUIDs: []string{"heat"}}}},
		"no sortable":     {Items: []plexpush.Item{{Type: "episode", GUIDs: []string{"x://e/1"}, Rating: r(5)}}},
		"between 0 and 1": {Items: []plexpush.Item{{Type: "movie", GUIDs: []string{"x://m/1"}, Rating: r(11)}}},
	} {
		err := d.Validate()
		require.ErrorIs(t, err, plexpush.ErrInvalid, says)
		require.ErrorContains(t, err, says)
	}

	require.NoError(t, plexpush.Sync{Files: []plexpush.SyncFile{{ID: "a", Version: "v", Keys: []string{"s01e02"}}, {ID: "b"}}}.Validate())
	for says, s := range map[string]plexpush.Sync{
		"not a file id":   {Files: []plexpush.SyncFile{{ID: "a_b"}}},
		"listed twice":    {Files: []plexpush.SyncFile{{ID: "a"}, {ID: "a"}}},
		"not an item key": {Files: []plexpush.SyncFile{{ID: "a", Keys: []string{"e#1"}}}},
	} {
		err := s.Validate()
		require.ErrorIs(t, err, plexpush.ErrInvalid, says)
		require.ErrorContains(t, err, says)
	}
}
