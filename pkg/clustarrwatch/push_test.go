package clustarrwatch_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	"github.com/mediactl/clusterplex/pkg/plexproject"
)

// startPushed runs a watcher whose library is pushed, over the Movies
// section and, with tv, a TV one too, and waits until it takes calls.
func startPushed(t *testing.T, rp *recordingProjector, p *pms, tv bool, tweak func(*clustarrwatch.Watcher)) (*clustarrwatch.Watcher, func() int) {
	t.Helper()
	sections := movieSections()
	if tv {
		p.tv.Store(true)
		sections["2"] = clustarrwatch.SectionIDs{Section: 2, Location: 20, Locations: []clustarrwatch.SectionLocation{{ID: 20, Root: "/media/tv"}}}
	}
	var w *clustarrwatch.Watcher
	dyn, _, _ := startWith(t, p, func(x *clustarrwatch.Watcher) {
		withProjectionOf(rp, time.Hour, &sectionsOf{m: sections})(x)
		x.Pushed = true
		if tweak != nil {
			tweak(x)
		}
		w = x
	})
	require.Eventually(t, func() bool {
		_, err := w.RemovePushed(context.Background(), "warm-up")
		return err == nil
	}, 5*time.Second, 5*time.Millisecond)
	return w, func() int { return len(dyn.Actions()) }
}

func oneChange(uid string) func(string) ([]plexproject.Change, error) {
	return func(mapped string) ([]plexproject.Change, error) {
		return []plexproject.Change{{UID: uid, PlexPath: mapped, SeedKey: "v1"}}, nil
	}
}

// A pushed file is applied to the library its path is in -- the pusher's
// path mapped, the section's ids, the location it falls under -- and its
// rows that are no longer its own are removed: an item it dropped, and its
// rows in any other library, which a file that moved leaves behind. Nothing
// of clustarr's is read for it.
func TestAPushedFileIsAppliedToTheLibraryItsPathIsIn(t *testing.T) {
	rp := &recordingProjector{fileRows: map[string]int{"1:f1": 1, "2:f1": 1}}
	w, read := startPushed(t, rp, &pms{}, true, nil)
	ctx := context.Background()

	out, err := w.ApplyPushed(ctx, "f1", "/data/media/movies2/Heat (1995)/Heat.mkv", func(mapped string) ([]plexproject.Change, error) {
		return []plexproject.Change{
			{UID: "f1", PlexPath: mapped, SeedKey: "v1"},
			{UID: "f1#e2", PlexPath: mapped, SeedKey: "v1"},
		}, nil
	})
	require.NoError(t, err)
	require.Equal(t, clustarrwatch.PushedFile{Section: "1", Applied: 2, Removed: 2}, out)
	got := rp.Applied()
	require.Len(t, got, 2)
	require.Equal(t, int64(1), got[0].section)
	require.Equal(t, int64(11), got[0].location, "the location the path falls under")
	require.Equal(t, "/media/movies2/Heat (1995)/Heat.mkv", got[0].change.PlexPath)
	require.Equal(t, "f1#e2", got[1].change.UID)
	var removed []string
	for _, e := range rp.Events() {
		if strings.HasPrefix(e, "deletefile:") && !strings.Contains(e, "warm-up") {
			removed = append(removed, e)
		}
	}
	require.ElementsMatch(t, []string{"deletefile:1:f1:f1,f1#e2", "deletefile:2:f1:"}, removed,
		"its own library keeps the rows it has now; any other loses the file")
	require.Zero(t, read(), "nothing of clustarr's is listed or watched")
}

// What cannot be applied says why, and applies nothing.
func TestAPushedFileThatCannotBeAppliedSaysWhy(t *testing.T) {
	rp := &recordingProjector{}
	w, _ := startPushed(t, rp, &pms{}, false, nil)
	ctx := context.Background()

	_, err := w.ApplyPushed(ctx, "f1", "/somewhere/else/Heat.mkv", oneChange("f1"))
	require.ErrorIs(t, err, clustarrwatch.ErrNoMapping)
	_, err = w.ApplyPushed(ctx, "f1", "/data/media/music/Album/01.flac", oneChange("f1"))
	require.ErrorIs(t, err, clustarrwatch.ErrNoLibrary)
	invalid := errors.New("the document is invalid")
	_, err = w.ApplyPushed(ctx, "f1", "/data/media/movies/Heat (1995)/Heat.mkv", func(string) ([]plexproject.Change, error) { return nil, invalid })
	require.ErrorIs(t, err, invalid)
	require.Empty(t, rp.Applied())
}

// A watcher that reads clustarr's resources itself takes no pushed library:
// two sources would write one row against each other.
func TestAWatchingDeploymentTakesNoPushedLibrary(t *testing.T) {
	rp := &recordingProjector{}
	var w *clustarrwatch.Watcher
	startWith(t, &pms{}, func(x *clustarrwatch.Watcher) { withProjection(rp, time.Hour)(x); w = x }, movie("m1", "Heat"))
	require.Eventually(t, func() bool { return len(rp.Swept()) >= 1 }, 5*time.Second, 10*time.Millisecond)
	ctx := context.Background()
	_, err := w.ApplyPushed(ctx, "f1", "/data/media/movies/Heat (1995)/Heat.mkv", oneChange("f1"))
	require.ErrorIs(t, err, clustarrwatch.ErrNotPushed)
	_, err = w.RemovePushed(ctx, "f1")
	require.ErrorIs(t, err, clustarrwatch.ErrNotPushed)
	_, err = w.TellItems(ctx, nil)
	require.ErrorIs(t, err, clustarrwatch.ErrNotPushed)
	_, err = w.SyncPushed(ctx, nil, true)
	require.ErrorIs(t, err, clustarrwatch.ErrNotPushed)
	require.Empty(t, rp.Applied())
}

// Items tell their ratings under every guid a row may carry, written with
// the ratings pass's own statement, and an item whose provider answer
// changed is refreshed by the row Plex holds it under, whichever guid that
// row still carries.
func TestToldItemsAreRatedAndRefreshed(t *testing.T) {
	rp := &recordingProjector{}
	p := &pms{}
	w, _ := startPushed(t, rp, p, false, nil)
	out, err := w.TellItems(context.Background(), []clustarrwatch.PushedItem{
		{GUIDs: []string{"plex://movie/5d77", "tv.plex.agents.custom.clustarr.movies://movie/m1"},
			Rating: plexproject.Rating{Critic: 87, Audience: 83}, Rated: true, Refresh: true},
		{GUIDs: []string{"tv.plex.agents.custom.clustarr.movies://movie/unrated"}, Rated: true},
		{GUIDs: []string{"tv.plex.agents.custom.clustarr.movies://movie/not-told"}},
	})
	require.NoError(t, err)
	require.Equal(t, 1, out.Refreshes)
	require.Equal(t, map[string]plexproject.Rating{
		"plex://movie/5d77": {Critic: 87, Audience: 83},
		"tv.plex.agents.custom.clustarr.movies://movie/m1":      {Critic: 87, Audience: 83},
		"tv.plex.agents.custom.clustarr.movies://movie/unrated": {},
	}, rp.Ratings(1), "an item told it has none is held at none; one that tells no rating is left out")
	require.Eventually(t, func() bool {
		return strings.Contains(strings.Join(p.Calls(), "\n"), "PUT /library/metadata/42/refresh")
	}, 5*time.Second, 10*time.Millisecond, "found by its second guid, refreshed by its row")
}

// A sync compares the pusher's whole library with the stamps on Plex's
// rows: a row no file names goes, and a file with no row, a missing row or
// another version is asked for. A file the pusher cannot describe yet keeps
// its rows and is not asked for.
func TestASyncSaysWhatIsNeededAndRemovesWhatNoFileNames(t *testing.T) {
	rp := &recordingProjector{stamps: map[int64]map[string]string{1: {
		"a": "v1", "b": "v1", "b#e2": "v1", "d": "v1", "held": "old", "gone": "v0",
	}}}
	w, _ := startPushed(t, rp, &pms{}, false, nil)
	out, err := w.SyncPushed(context.Background(), []clustarrwatch.SyncedFile{
		{ID: "a", Version: "v1", UIDs: []string{"a"}},
		{ID: "b", Version: "v2", UIDs: []string{"b", "b#e2"}},
		{ID: "c", Version: "v1", UIDs: []string{"c"}},
		{ID: "d", Version: "v1", UIDs: []string{"d", "d#e9"}},
		{ID: "held", Version: "", UIDs: []string{"held"}},
	}, false)
	require.NoError(t, err)
	require.Equal(t, clustarrwatch.PushedSync{Needed: []string{"b", "c", "d"}, Deleted: 1, Current: 1}, out)
	require.Equal(t, []deleted{{1, "gone"}}, rp.Deleted())
}

// A sync that would empty the library, or remove more than half of it, is
// what a pusher that has not read its own library looks like: refused
// unless forced.
func TestASyncThatWouldRemoveTooMuchIsRefused(t *testing.T) {
	rp := &recordingProjector{stamps: map[int64]map[string]string{1: {"a": "v1", "b": "v1", "c": "v1"}}}
	w, _ := startPushed(t, rp, &pms{}, false, nil)
	ctx := context.Background()

	_, err := w.SyncPushed(ctx, nil, false)
	require.ErrorIs(t, err, clustarrwatch.ErrSyncRefused)
	_, err = w.SyncPushed(ctx, []clustarrwatch.SyncedFile{{ID: "a", Version: "v1", UIDs: []string{"a"}}}, false)
	require.ErrorIs(t, err, clustarrwatch.ErrSyncRefused)
	require.Empty(t, rp.Deleted())

	out, err := w.SyncPushed(ctx, []clustarrwatch.SyncedFile{{ID: "a", Version: "v1", UIDs: []string{"a"}}}, true)
	require.NoError(t, err)
	require.Equal(t, 2, out.Deleted)
	require.Equal(t, 1, out.Current)
}

// Plex's "Scan library" of a pushed library sweeps the files gone from
// disk, which cluster-plex can see itself, and asks the pusher for a sync,
// which only it can answer; the next sync takes the ask away.
func TestAScanOfAPushedLibrarySweepsAndAsksForASync(t *testing.T) {
	rp := &recordingProjector{}
	w, _ := startPushed(t, rp, &pms{}, false, nil)
	require.False(t, w.SyncWanted())
	_, ok, err := w.ReconcileSection(context.Background(), "1", "/media/movies/Heat (1995)")
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, rp.Swept(), swept{1, plexproject.SweepScope{Folder: "/media/movies/Heat (1995)"}})
	require.Empty(t, rp.Applied(), "nothing is reconciled from a cache it does not have")
	require.True(t, w.SyncWanted())
	_, err = w.SyncPushed(context.Background(), []clustarrwatch.SyncedFile{{ID: "a", Version: "v1", UIDs: []string{"a"}}}, false)
	require.NoError(t, err)
	require.False(t, w.SyncWanted())
}

// With no cache to read ratings from, what a refresh erased is put back
// from the badges Plex itself stored at that refresh: in the pass, and at
// once for a section with an item Plex has just finished with.
func TestAPushedLibrarysErasedRatingsComeBackFromPlexsBadges(t *testing.T) {
	rp := &recordingProjector{}
	p := &pms{events: make(chan string, 8)}
	startPushed(t, rp, p, false, func(w *clustarrwatch.Watcher) {
		w.SweepDelay = 10 * time.Millisecond
		w.RatingsResync = time.Hour
	})
	require.Eventually(t, func() bool { return rp.BadgeFills(1) == 1 && rp.PosterPasses(1) == 1 },
		5*time.Second, 10*time.Millisecond, "the first pass")
	p.events <- timeline("com.plexapp.plugins.library", "1", 77, 5)
	require.Eventually(t, func() bool { return rp.BadgeFills(1) == 2 && rp.PosterPasses(1) == 2 },
		5*time.Second, 10*time.Millisecond)
	require.Zero(t, rp.RatingPasses(1), "no rating is read from a clustarr resource")
}

// startWatching runs a watcher that reads clustarr's resources itself (talos
// today) over the Movies section, and waits until it has swept once.
func startWatching(t *testing.T, rp *recordingProjector) *clustarrwatch.Watcher {
	t.Helper()
	var w *clustarrwatch.Watcher
	startWith(t, &pms{}, func(x *clustarrwatch.Watcher) { withProjection(rp, time.Hour)(x); w = x }, movie("m1", "Heat"))
	require.Eventually(t, func() bool { return len(rp.Swept()) >= 1 }, 5*time.Second, 10*time.Millisecond)
	return w
}

func writes(rp *recordingProjector, uids ...string) []string {
	var out []string
	for _, e := range rp.Events() {
		for _, prefix := range []string{"deletefile:", "delete:"} {
			if strings.HasPrefix(e, prefix) {
				out = append(out, e)
			}
		}
	}
	return out
}

// A dry run is answered under watch, where the real calls are refused: the
// file is planned at the section its path is in, the rows it would lose
// counted, and nothing is applied or deleted.
func TestADryRunOfAFileIsAnsweredUnderWatchAndWritesNothing(t *testing.T) {
	rp := &recordingProjector{fileRows: map[string]int{"1:f1": 2}}
	w := startWatching(t, rp)
	ctx := context.Background()
	before := len(rp.Applied())

	out, err := w.PlanPushed(ctx, "f1", "/data/media/movies2/Heat (1995)/Heat.mkv", func(mapped string) ([]plexproject.Change, error) {
		return []plexproject.Change{{UID: "f1", PlexPath: mapped, SeedKey: "v1"}, {UID: "f1#e2", PlexPath: mapped, SeedKey: "v1"}}, nil
	})
	require.NoError(t, err)
	require.Equal(t, "1", out.Section)
	require.Len(t, out.Changes, 2)
	require.Equal(t, 2, out.WouldRemove)
	require.Contains(t, rp.Events(), "plan:1:f1#e2")
	require.Contains(t, rp.Events(), "countfile:1:f1:f1,f1#e2")
	require.Equal(t, before, len(rp.Applied()), "nothing is applied")
	require.Empty(t, writes(rp), "nothing is deleted")

	_, err = w.PlanPushed(ctx, "f1", "/somewhere/else/Heat.mkv", oneChange("f1"))
	require.ErrorIs(t, err, clustarrwatch.ErrNoMapping)
	_, err = w.ApplyPushed(ctx, "f1", "/data/media/movies/Heat (1995)/Heat.mkv", oneChange("f1"))
	require.ErrorIs(t, err, clustarrwatch.ErrNotPushed, "the real call is still refused")
}

// A dry run of a sync says what a sync would remove, lists the stamps
// (sorted, at most fifty) and removes none, and leaves the ask for a sync
// as it was. It is refused where a sync is.
func TestADryRunOfASyncListsWhatItWouldRemoveAndRemovesNone(t *testing.T) {
	stamps := map[string]string{"keep": "v1"}
	for i := range 60 {
		stamps[fmt.Sprintf("gone-%02d", i)] = "v0"
	}
	rp := &recordingProjector{stamps: map[int64]map[string]string{1: stamps}}
	w, _ := startPushed(t, rp, &pms{}, false, nil)
	ctx := context.Background()
	_, _, err := w.ReconcileSection(ctx, "1", "/media/movies/Heat (1995)")
	require.NoError(t, err)
	require.True(t, w.SyncWanted())

	files := []clustarrwatch.SyncedFile{{ID: "keep", Version: "v1", UIDs: []string{"keep"}}, {ID: "new", Version: "v1", UIDs: []string{"new"}}}
	_, err = w.PlanSync(ctx, files, false)
	require.ErrorIs(t, err, clustarrwatch.ErrSyncRefused, "60 of 61 rows is refused as the real sync refuses it")
	_, err = w.PlanSync(ctx, nil, false)
	require.ErrorIs(t, err, clustarrwatch.ErrSyncRefused)

	out, err := w.PlanSync(ctx, files, true)
	require.NoError(t, err)
	require.True(t, out.DryRun)
	require.Equal(t, 60, out.Deleted, "the count that would be removed")
	require.Len(t, out.WouldDelete, 50)
	require.Equal(t, "gone-00", out.WouldDelete[0])
	require.Equal(t, "gone-49", out.WouldDelete[49])
	require.Equal(t, []string{"new"}, out.Needed)
	require.Equal(t, 1, out.Current)
	require.Empty(t, rp.Deleted(), "nothing is removed")
	require.True(t, w.SyncWanted(), "the ask for a sync stays")

	// Under watch the same dry run is answered, and the real sync is not.
	wr := startWatching(t, &recordingProjector{stamps: map[int64]map[string]string{1: {"a": "v1", "b": "v1", "c": "v1"}}})
	dry, err := wr.PlanSync(ctx, []clustarrwatch.SyncedFile{{ID: "a", Version: "v1", UIDs: []string{"a"}}, {ID: "b", Version: "v1", UIDs: []string{"b"}}}, false)
	require.NoError(t, err)
	require.Equal(t, []string{"c"}, dry.WouldDelete)
	_, err = wr.SyncPushed(ctx, nil, true)
	require.ErrorIs(t, err, clustarrwatch.ErrNotPushed)
}

// Told items, dry: the rows whose ratings would change and the refreshes
// that would be asked, nothing written and nothing queued.
func TestADryRunOfItemsCountsRatingsAndRefreshesAndQueuesNone(t *testing.T) {
	rp := &recordingProjector{}
	w := startWatching(t, rp)
	out, err := w.PlanItems(context.Background(), []clustarrwatch.PushedItem{
		{GUIDs: []string{"tv.plex.agents.custom.clustarr.movies://movie/m1"}, Rating: plexproject.Rating{Critic: 87}, Rated: true, Refresh: true},
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, out.RatingRows)
	require.Equal(t, 1, out.Refreshes, "found by its guid, not asked")
	require.Len(t, out.Changes, 1)
	require.NotEqual(t, int64(87), rp.Ratings(1)["tv.plex.agents.custom.clustarr.movies://movie/m1"].Critic, "the rating told is not written")
	_, err = w.TellItems(context.Background(), nil)
	require.ErrorIs(t, err, clustarrwatch.ErrNotPushed)
}
