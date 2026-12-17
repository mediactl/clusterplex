package collections_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/mediactl/clusterplex/pkg/plex/collections"
)

// ratingOf is the content rating Plex holds on collection rk, and whether
// the field is locked.
func ratingOf(f *fakePMS, rk string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cols[rk].ContentRating, f.cols[rk].RatingLocked
}

func ratingWrites(f *fakePMS) []write {
	var out []write
	for _, w := range f.allWrites() {
		if _, ok := w.Query["contentRating.value"]; ok {
			out = append(out, w)
		}
	}
	return out
}

func upRated(rating string) collections.Spec {
	s := up()
	if rating != "" {
		s.ContentRating = &rating
	}
	return s
}

func TestSyncPutsTheSpecsContentRatingOnACreatedCollectionLockedAndRecordsIt(t *testing.T) {
	f := newFakePMS(t)
	out := syncer(f).Sync(t.Context(), ns, upRated("G"), collections.Previous{})
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	got, locked := ratingOf(f, out.RatingKey)
	assert.Equal(t, "G", got)
	assert.True(t, locked, "no refresh replaces it")
	assert.Equal(t, "G", out.ContentRating, "the status records what this controller keeps on it")
	ws := ratingWrites(f)
	require.Len(t, ws, 1)
	assert.Equal(t, "18", ws[0].Query.Get("type"), "a collection")
	assert.Equal(t, out.RatingKey, ws[0].Query.Get("id"))
}

func TestSyncLeavesTheContentRatingAloneWhenItIsAsAsked(t *testing.T) {
	f := newFakePMS(t)
	rk := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP"), ContentRating: "G", RatingLocked: true})
	out := syncer(f).Sync(t.Context(), ns, upRated("G"), collections.Previous{RatingKey: rk, Adopted: true})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Empty(t, f.allWrites(), "Plex holds it already: one set by hand is taken up as it is")
	assert.Equal(t, "G", out.ContentRating)
}

func TestSyncChangesARatingThatDiffersAndTakesOffOneItPutOnThatIsNoLongerStated(t *testing.T) {
	f := newFakePMS(t)
	rk := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP"), ContentRating: "G", RatingLocked: true})
	prev := collections.Previous{RatingKey: rk, Adopted: true, ContentRating: "G"}

	out := syncer(f).Sync(t.Context(), ns, upRated("PG"), prev)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	got, locked := ratingOf(f, rk)
	assert.Equal(t, "PG", got)
	assert.True(t, locked)
	assert.Equal(t, "PG", out.ContentRating)
	assert.Contains(t, out.PutBack, "contentRating")

	// The spec states none any more: what was put on goes, unlocked, and
	// the status keeps none.
	prev.ContentRating = out.ContentRating
	out = syncer(f).Sync(t.Context(), ns, upRated(""), prev)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	got, locked = ratingOf(f, rk)
	assert.Empty(t, got)
	assert.False(t, locked, "Plex's own is Plex's again")
	assert.Empty(t, out.ContentRating)

	// And nothing more is sent once it is gone.
	n := len(f.allWrites())
	prev.ContentRating = out.ContentRating
	out = syncer(f).Sync(t.Context(), ns, upRated(""), prev)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Len(t, f.allWrites(), n)
}

func TestSyncLeavesARatingSomebodySetInPlex(t *testing.T) {
	f := newFakePMS(t)
	rk := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP"), ContentRating: "PG-13", RatingLocked: true})

	// Never stated and never put on by this controller.
	out := syncer(f).Sync(t.Context(), ns, upRated(""), collections.Previous{RatingKey: rk, Adopted: true})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Empty(t, f.allWrites())

	// Put on by this controller as G, changed in Plex since, and no longer
	// stated: the one Plex holds is somebody's, and stays.
	out = syncer(f).Sync(t.Context(), ns, upRated(""), collections.Previous{RatingKey: rk, Adopted: true, ContentRating: "G"})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Empty(t, f.allWrites())
	got, locked := ratingOf(f, rk)
	assert.Equal(t, "PG-13", got)
	assert.True(t, locked)
	assert.Empty(t, out.ContentRating, "and the status no longer claims one")
}

func TestASyncThatDoesNotReachPlexKeepsTheRatingItRecorded(t *testing.T) {
	f := newFakePMS(t)
	spec := upRated("G")
	spec.Library = "No such library"
	out := syncer(f).Sync(t.Context(), ns, spec, collections.Previous{RatingKey: "77", ContentRating: "G"})
	require.False(t, collections.Healthy(out.Reason), out.Reason)
	assert.Equal(t, "G", out.ContentRating)
}

func TestTheControllerPutsTheContentRatingOnPlexAndInTheStatus(t *testing.T) {
	spec := upResource()
	spec["contentRating"] = "TV-G"
	h := newHarness(t, true, plexCollection("up", time.Now().Add(-time.Hour), spec))
	rk := h.f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, ChildCount: 8, Content: storedContent(t, "1", "UP")})
	h.run(t)

	require.Eventually(t, func() bool {
		got, _, _ := unstructured.NestedString(h.get(t, "up").Object, "status", "contentRating")
		return got != ""
	}, 5*time.Second, 10*time.Millisecond)
	got, _, _ := unstructured.NestedString(h.get(t, "up").Object, "status", "contentRating")
	assert.Equal(t, "TV-G", got)
	held, locked := ratingOf(h.f, rk)
	assert.Equal(t, "TV-G", held)
	assert.True(t, locked)

	// The resource states none any more: the controller reads from its
	// status that the rating is its own, and takes it off.
	u := h.get(t, "up")
	unstructured.RemoveNestedField(u.Object, "spec", "contentRating")
	u.SetGeneration(2)
	_, err := h.dyn.Resource(collections.GVR).Namespace(ns).Update(t.Context(), u, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		held, _ := ratingOf(h.f, rk)
		return held == ""
	}, 5*time.Second, 10*time.Millisecond)
	// The status it applies next states none, which an apply releases.
	require.Eventually(t, func() bool {
		sent := h.sentStatus(t, "up")
		_, stated := sent["contentRating"]
		return sent["observedGeneration"] == float64(2) && !stated
	}, 5*time.Second, 10*time.Millisecond)
}
