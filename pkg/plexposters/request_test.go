package plexposters

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What Plex for iOS asks for in a library grid (talos, 2026-11-28): one
// square box, cover, a JPEG. A server answers only a request whose every
// parameter it understands.
func TestParseSaysWhatAServerNeeds(t *testing.T) {
	const grid = "/photo/:/transcode?width=360&height=360&minSize=1&format=jpeg&url=%2Flibrary%2Fmetadata%2F42%2Fthumb%2F1700000000"
	for _, tc := range []struct {
		name       string
		target     string
		format     string
		understood bool
		cover      bool
	}{
		{"the phone's grid", grid, "jpeg", true, true},
		{"a season list fits the box", "/photo/:/transcode?width=360&height=360&minSize=0&format=jpeg&url=%2Flibrary%2Fmetadata%2F42%2Fthumb%2F1700000000", "jpeg", true, false},
		{"no minSize fits the box", "/photo/:/transcode?width=360&height=360&url=%2Flibrary%2Fmetadata%2F42%2Fthumb%2F1700000000", "", true, false},
		{"what a client says of itself is understood", grid + "&X-Plex-Token=t&X-Plex-Platform=Chrome", "jpeg", true, true},
		{"a parameter a server does not know", grid + "&blur=20", "jpeg", false, true},
		{"another format is said as sent", "/photo/:/transcode?width=360&height=360&minSize=1&format=png&url=%2Flibrary%2Fmetadata%2F42%2Fthumb%2F1700000000", "png", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, ok := Parse(httptest.NewRequest("GET", tc.target, nil))
			require.True(t, ok)
			assert.Equal(t, tc.format, r.Format)
			assert.Equal(t, tc.understood, r.Understood)
			assert.Equal(t, tc.cover, r.Cover())
			assert.Equal(t, TargetPoster, r.Target)
			assert.EqualValues(t, 42, r.Item)
		})
	}
}
