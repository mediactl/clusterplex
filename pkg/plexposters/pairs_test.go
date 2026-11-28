package plexposters

import (
	"context"
	"crypto/sha1" //nolint:gosec // Plex names a downloaded poster by the SHA-1 of its URL
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nameOf is the name Plex gives the poster it downloaded from url.
func nameOf(url string) string {
	sum := sha1.Sum([]byte(url)) //nolint:gosec // as above
	return hex.EncodeToString(sum[:])
}

// A twin is fetched from clustarr's UI by the path the list gives, so only
// a path under /art that asks for the compact size is kept: the list is
// read over the cluster's network, and what it names is fetched.
func TestPairsGiveTheTwinsPath(t *testing.T) {
	const (
		good    = "https://c.example/art/movie/u/poster?v=abc"
		abroad  = "https://c.example/art/movie/v/poster?v=abc"
		regular = "https://c.example/art/movie/w/poster?v=abc"
		rooted  = "https://c.example/art/movie/x/poster?v=abc"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"posters":[
			{"url":"`+good+`","compact":"/art/movie/u/poster?size=compact&v=def"},
			{"url":"`+abroad+`","compact":"https://evil.example/art/movie/v/poster?size=compact"},
			{"url":"`+regular+`","compact":"/art/movie/w/poster?v=def"},
			{"url":"`+rooted+`","compact":"//evil.example/art/x?size=compact"}]}`)
	}))
	defer srv.Close()
	p := &Pairs{URL: srv.URL, Logger: slog.New(slog.DiscardHandler)}
	require.NoError(t, p.Refresh(context.Background()))

	path, ok := p.Compact(nameOf(good))
	assert.True(t, ok)
	assert.Equal(t, "/art/movie/u/poster?size=compact&v=def", path)
	assert.True(t, p.Has(nameOf(good)))
	for _, url := range []string{abroad, regular, rooted, "https://c.example/unknown"} {
		_, ok := p.Compact(nameOf(url))
		assert.False(t, ok, url)
		assert.False(t, p.Has(nameOf(url)), url)
	}
	assert.Equal(t, 1, p.Len())
}
