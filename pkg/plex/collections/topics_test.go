package collections_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plex/api"
	"github.com/mediactl/clusterplex/pkg/plex/collections"
)

// The vectors are clustarr's (topics.Label); the two repos compute the
// slug alike or a person's avoid hides nothing.
func TestTopicLabelIsClustarrsLabelByteForByte(t *testing.T) {
	for _, tc := range []struct{ topic, want string }{
		{"LGBTQ+", "Clustarr-topic-lgbtq"},
		{"Sci-Fi & Fantasy", "Clustarr-topic-scififantasy"},
		{" Westerns ", "Clustarr-topic-westerns"},
		{"Film Noir", "Clustarr-topic-filmnoir"},
		{"Pokémon", "Clustarr-topic-pokémon"},
		{"アニメ", "Clustarr-topic-アニメ"},
		{"+-!", ""},
		{"", ""},
	} {
		assert.Equal(t, tc.want, collections.TopicLabel(tc.topic), tc.topic)
	}
}

func TestTopicsAreLabelsOnTheCollectionAndAreTakenOffWhenDropped(t *testing.T) {
	f := newFakePMS(t)
	spec := up()
	spec.Labels = []string{"clustarr-rec-7"}
	spec.Topics = []string{"Westerns", "Film Noir", "westerns", "+-!"}

	out := syncer(f).Sync(t.Context(), ns, spec, collections.Previous{})
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	want := []string{"clustarr-rec-7", "Clustarr-topic-westerns", "Clustarr-topic-filmnoir"}
	assert.ElementsMatch(t, want, labelsOf(f, out.RatingKey))
	assert.Equal(t, want, out.Labels, "the status records them: the spec's, then the topics', once each")

	// The same spec changes nothing.
	n := len(f.allWrites())
	again := syncer(f).Sync(t.Context(), ns, spec, collections.Previous{RatingKey: out.RatingKey, Labels: out.Labels})
	assert.Empty(t, again.PutBack, again.Message)
	assert.Len(t, f.allWrites(), n)

	// A topic dropped is taken off; a label a person put on stays.
	f.col(out.RatingKey).Labels = append(f.col(out.RatingKey).Labels, "by-hand")
	spec.Topics = []string{"Westerns"}
	again = syncer(f).Sync(t.Context(), ns, spec, collections.Previous{RatingKey: out.RatingKey, Labels: out.Labels})
	assert.ElementsMatch(t, []string{"clustarr-rec-7", "Clustarr-topic-westerns", "by-hand"}, labelsOf(f, out.RatingKey))
	assert.Equal(t, []string{"clustarr-rec-7", "Clustarr-topic-westerns"}, again.Labels)

	// All topics dropped, and no label of the spec's: what it put on goes.
	spec.Topics, spec.Labels = nil, nil
	again = syncer(f).Sync(t.Context(), ns, spec, collections.Previous{RatingKey: out.RatingKey, Labels: again.Labels})
	assert.Equal(t, []string{"by-hand"}, labelsOf(f, out.RatingKey))
	assert.Empty(t, again.Labels)
}

func TestTopicLabelsGoOnACollectionOfAnySpecForm(t *testing.T) {
	f := newFakePMS(t)
	f.setItems("1", "1", api.Item{RatingKey: "2", GUID: "plex://movie/a"})
	spec := smartGhibli(spirited)
	spec.Topics = []string{"Westerns"}
	out := memberSyncer(f, &guids{m: ghibliGUIDs}).Sync(t.Context(), ns, spec, collections.Previous{})
	require.Equal(t, collections.ReasonCreated, out.Reason, out.Message)
	assert.Equal(t, []string{"Clustarr-topic-westerns"}, labelsOf(f, out.RatingKey))
}
