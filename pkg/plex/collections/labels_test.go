package collections_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/mediactl/clusterplex/pkg/plex/collections"
)

// labelsOf is the labels Plex holds on collection rk.
func labelsOf(f *fakePMS, rk string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cols[rk].Labels...)
}

func labelWrites(f *fakePMS) []write {
	var out []write
	for _, w := range f.allWrites() {
		for k := range w.Query {
			if len(k) > 6 && k[:6] == "label[" {
				out = append(out, w)
				break
			}
		}
	}
	return out
}

func upWithLabels(labels ...string) collections.Spec {
	s := up()
	s.Labels = labels
	return s
}

func TestSyncPutsTheSpecsLabelsOnACreatedCollectionAndRecordsThem(t *testing.T) {
	f := newFakePMS(t)
	out := syncer(f).Sync(t.Context(), ns, upWithLabels("clustarr-rec-7", "other"), collections.Previous{})
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	assert.ElementsMatch(t, []string{"clustarr-rec-7", "other"}, labelsOf(f, out.RatingKey))
	assert.Equal(t, []string{"clustarr-rec-7", "other"}, out.Labels, "the status lists what the spec asks for")
	for _, w := range labelWrites(f) {
		assert.Equal(t, "PUT", w.Method)
		assert.Equal(t, "18", w.Query.Get("type"), "a collection")
		assert.Equal(t, out.RatingKey, w.Query.Get("id"))
		assert.Equal(t, "1", w.Query.Get("label.locked"))
	}
}

func TestSyncLeavesLabelsAloneWhenTheyAreAsAsked(t *testing.T) {
	f := newFakePMS(t)
	rk := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP"), Labels: []string{"Clustarr-Rec-7"}})
	out := syncer(f).Sync(t.Context(), ns, upWithLabels("clustarr-rec-7"), collections.Previous{RatingKey: rk, Adopted: true, Labels: []string{"clustarr-rec-7"}})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Empty(t, f.allWrites(), "Plex holds it, though in another case")
	assert.Equal(t, []string{"clustarr-rec-7"}, out.Labels)
}

func TestSyncTakesOffALabelItPutOnAndNoLongerWantsAndKeepsAnyoneElses(t *testing.T) {
	f := newFakePMS(t)
	rk := f.add(fakeCollection{
		Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP"),
		Labels: []string{"clustarr-rec-7", "by-hand"},
	})
	prev := collections.Previous{RatingKey: rk, Adopted: true, Labels: []string{"clustarr-rec-7"}}

	out := syncer(f).Sync(t.Context(), ns, upWithLabels("clustarr-rec-8"), prev)
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.ElementsMatch(t, []string{"clustarr-rec-8", "by-hand"}, labelsOf(f, rk), "the old one is off, a person's own label stays")
	assert.Equal(t, []string{"clustarr-rec-8"}, out.Labels)

	// The spec lists none: what was put on goes, and the status keeps none.
	prev.Labels = out.Labels
	out = syncer(f).Sync(t.Context(), ns, upWithLabels(), prev)
	assert.Equal(t, []string{"by-hand"}, labelsOf(f, rk))
	assert.Empty(t, out.Labels)
}

func TestSyncAsksPlexNothingAboutLabelsWhenNoneAreWantedOrHeld(t *testing.T) {
	f := newFakePMS(t)
	rk := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP"), Labels: []string{"by-hand"}})
	out := syncer(f).Sync(t.Context(), ns, up(), collections.Previous{RatingKey: rk, Adopted: true})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Empty(t, f.allWrites())
	assert.Equal(t, []string{"by-hand"}, labelsOf(f, rk), "a label no one here put on is none of ours")
}

// noLabels is a Plex API with no label editing: an older fake.
type noLabels struct{ collections.PMS }

func TestAPMSThatCannotEditLabelsSkipsThem(t *testing.T) {
	f := newFakePMS(t)
	rk := f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, Content: storedContent(t, "1", "UP")})
	s := syncer(f)
	s.PMS = noLabels{f.client()}
	out := s.Sync(t.Context(), ns, upWithLabels("clustarr-rec-7"), collections.Previous{RatingKey: rk, Adopted: true})
	require.Equal(t, collections.ReasonSynced, out.Reason, out.Message)
	assert.Empty(t, labelWrites(f))
}

func TestTheControllerPutsTheLabelsOnPlexAndInTheStatus(t *testing.T) {
	spec := upResource()
	spec["labels"] = []any{"clustarr-rec-7"}
	h := newHarness(t, true, plexCollection("up", time.Now().Add(-time.Hour), spec))
	rk := h.f.add(fakeCollection{Section: "1", Title: "UP", Subtype: "movie", Smart: true, ChildCount: 8, Content: storedContent(t, "1", "UP")})
	h.run(t)

	require.Eventually(t, func() bool {
		got, _, _ := unstructured.NestedStringSlice(h.get(t, "up").Object, "status", "labels")
		return len(got) == 1
	}, 5*time.Second, 10*time.Millisecond)
	got, _, _ := unstructured.NestedStringSlice(h.get(t, "up").Object, "status", "labels")
	assert.Equal(t, []string{"clustarr-rec-7"}, got)
	assert.Equal(t, []string{"clustarr-rec-7"}, labelsOf(h.f, rk))
}
