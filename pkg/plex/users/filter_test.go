package users_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mediactl/clusterplex/pkg/plex/users"
)

func TestFilterEncodeParseRoundTrip(t *testing.T) {
	for name, tc := range map[string]struct {
		f    users.Filter
		wire string
	}{
		"empty":       {users.Filter{}, ""},
		"ratings":     {users.Filter{AllowRatings: []string{"G", "PG"}}, "contentRating=G%2CPG"},
		"all four":    {users.Filter{AllowRatings: []string{"G"}, ExcludeRatings: []string{"R", "NC-17"}, AllowLabels: []string{"kids"}, ExcludeLabels: []string{"private"}}, "contentRating=G|contentRating!=R%2CNC-17|label=kids|label!=private"},
		"labels only": {users.Filter{ExcludeLabels: []string{"private", "adult"}}, "label!=private%2Cadult"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.wire, tc.f.Encode())
			back := users.ParseFilter(tc.wire)
			assert.True(t, tc.f.Equal(&back), "%v != %v", tc.f, back)
		})
	}
}

func TestFilterParseIsTolerantAndOrderInsensitive(t *testing.T) {
	got := users.ParseFilter("label!=b,a|bogus=x|contentRating=PG%2cG|contentRating!=")
	assert.Equal(t, users.Filter{AllowRatings: []string{"PG", "G"}, ExcludeLabels: []string{"b", "a"}}, got)
	other := users.Filter{AllowRatings: []string{"G", "PG"}, ExcludeLabels: []string{"a", "b"}}
	assert.True(t, got.Equal(&other))
	diff := users.Filter{AllowRatings: []string{"G"}, ExcludeLabels: []string{"a", "b"}}
	assert.False(t, got.Equal(&diff))
	var nilF *users.Filter
	empty := users.Filter{}
	assert.True(t, nilF.Equal(&empty), "no filter equals an empty one")
}

func TestFilterPasses(t *testing.T) {
	for name, tc := range map[string]struct {
		f      *users.Filter
		rating string
		want   bool
	}{
		"no filter":      {nil, "R", true},
		"allow lists it": {&users.Filter{AllowRatings: []string{"G", "PG"}}, "PG", true},
		"allow omits it": {&users.Filter{AllowRatings: []string{"G", "PG"}}, "R", false},
		"exclude hides":  {&users.Filter{ExcludeRatings: []string{"R"}}, "R", false},
		"exclude spares": {&users.Filter{ExcludeRatings: []string{"R"}}, "PG", true},
		"labels only":    {&users.Filter{AllowLabels: []string{"kids"}}, "R", true},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, tc.want, tc.f.Passes(tc.rating)) })
	}
}
