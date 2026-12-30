package accounts_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
)

// A share's filters are read as plex.tv writes them, and a title is held to
// them as Plex holds the library's own: under a list of allowed ratings one
// with another rating, or with none, is not shown; a rating left out hides
// the titles that carry it and no other; every filter of the share holds.
func TestWhatAShareLetsATitleBeShown(t *testing.T) {
	for name, tc := range map[string]struct {
		filters               []string
		shown, hidden         []string
		needsRating, needsTag bool
	}{
		"no filter": {
			filters: []string{"", ""},
			shown:   []string{"", "G", "R", "Not Rated"},
		},
		"a label left out": {
			filters: []string{"", "label!=A+label+left+out%2CAnother"},
			shown:   []string{"", "G", "R"},
		},
		"the Younger Kid profile": {
			filters:     []string{"", youngerKid},
			shown:       []string{"G", "TV-G", "TV-Y", "tv-y", " G ", "UK: Uc", "fr/Tous publics", "0+", "US/TV-G"},
			hidden:      []string{"", "PG", "TV-Y7", "PG-13", "R", "TV-MA", "Not Rated", "UK:+Uc", "0-"},
			needsRating: true,
		},
		"ratings left out": {
			filters:     []string{"", "contentRating!=R,NC-17"},
			shown:       []string{"", "G", "PG-13", "Not Rated"},
			hidden:      []string{"R", "nc-17"},
			needsRating: true,
		},
		"the filter of every kind and the kind's own": {
			filters:     []string{"contentRating=G%2CPG%2CPG-13", "contentRating!=PG-13|label!=Some+label"},
			shown:       []string{"G", "PG"},
			hidden:      []string{"", "PG-13", "R"},
			needsRating: true,
		},
		"two lists of allowed ratings": {
			filters:     []string{"contentRating=G%2CPG", "contentRating=PG%2CPG-13"},
			shown:       []string{"PG"},
			hidden:      []string{"", "G", "PG-13"},
			needsRating: true,
		},
		"only what carries a label": {
			filters:  []string{"", "label=Family+night"},
			shown:    []string{"", "R"},
			needsTag: true,
		},
		"keys this package does not know, and parts with no value": {
			filters: []string{"genre=Horror|contentRating=|=G|contentRating", "year=1999"},
			shown:   []string{"", "R"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := plexaccounts.ParseLimits(tc.filters...)
			assert.Equal(t, tc.needsRating, l.NeedsRating())
			assert.Equal(t, tc.needsTag, l.NeedsLabel())
			for _, rating := range tc.shown {
				assert.True(t, l.Allows(rating), "%q is shown", rating)
			}
			for _, rating := range tc.hidden {
				assert.False(t, l.Allows(rating), "%q is not shown", rating)
			}
			if !tc.needsRating && !tc.needsTag {
				assert.Empty(t, l, "a filter that limits nothing outside the library is no limit")
			}
		})
	}
}
