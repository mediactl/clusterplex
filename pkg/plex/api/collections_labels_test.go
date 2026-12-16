package api_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectionDecodesItsLabels(t *testing.T) {
	c, _ := pms(t, map[string]string{"GET /library/metadata/9": `{"MediaContainer":{"Metadata":[{"ratingKey":"9","title":"Up next","Label":[{"tag":"clustarr-rec-7"},{"tag":"mine"}]}]}}`})
	col, err := c.Collection(t.Context(), "9")
	require.NoError(t, err)
	require.Len(t, col.Labels, 2)
	assert.Equal(t, "clustarr-rec-7", col.Labels[0].Tag)
	assert.Equal(t, "mine", col.Labels[1].Tag)
}

func TestEditCollectionLabelsAddsAndRemovesLockedAsPlexWebDoes(t *testing.T) {
	c, got := pms(t, map[string]string{"PUT /library/sections/1/all": `{}`})
	require.NoError(t, c.EditCollectionLabels(t.Context(), "1", "9", []string{"clustarr-rec-7", "other"}, []string{"old", "older"}))

	require.Len(t, *got, 2, "the additions are one request and the removals another")
	add, remove := (*got)[0], (*got)[1]
	for _, r := range *got {
		assert.Equal(t, http.MethodPut, r.Method)
		assert.Equal(t, "/library/sections/1/all", r.Path)
		assert.Equal(t, "18", r.Query.Get("type"), "a collection")
		assert.Equal(t, "9", r.Query.Get("id"))
		assert.Equal(t, "1", r.Query.Get("label.locked"), "locked, so a metadata refresh keeps it")
	}
	assert.Equal(t, "clustarr-rec-7", add.Query.Get("label[0].tag.tag"))
	assert.Equal(t, "other", add.Query.Get("label[1].tag.tag"))
	assert.Empty(t, add.Query.Get("label[].tag.tag-"))
	assert.Equal(t, "old,older", remove.Query.Get("label[].tag.tag-"))
	assert.Empty(t, remove.Query.Get("label[0].tag.tag"))
}

func TestEditCollectionLabelsSendsNothingWhenThereIsNothingToChange(t *testing.T) {
	c, got := pms(t, map[string]string{})
	require.NoError(t, c.EditCollectionLabels(t.Context(), "1", "9", nil, nil))
	assert.Empty(t, *got)

	only, got2 := pms(t, map[string]string{"PUT /library/sections/1/all": `{}`})
	require.NoError(t, only.EditCollectionLabels(t.Context(), "1", "9", []string{"a"}, nil))
	assert.Len(t, *got2, 1)
}

func TestEditCollectionLabelsReportsAFailure(t *testing.T) {
	c, _ := pms(t, map[string]string{})
	assert.Error(t, c.EditCollectionLabels(t.Context(), "1", "9", []string{"a"}, nil), "the test server answers 404")
}
