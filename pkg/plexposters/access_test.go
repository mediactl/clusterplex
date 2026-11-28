package plexposters

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePlex answers /library/metadata/<id> as Plex does for a token: 200 to
// the owner, 401 to anyone else, and records what it was asked.
type fakePlex struct {
	mu    sync.Mutex
	calls []*http.Request
	srv   *httptest.Server
}

func newFakePlex(t *testing.T) *fakePlex {
	t.Helper()
	p := &fakePlex{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.calls = append(p.calls, r.Clone(context.Background()))
		p.mu.Unlock()
		id := strings.TrimPrefix(r.URL.Path, "/library/metadata/")
		switch r.Header.Get("X-Plex-Token") {
		case "owner":
			_, _ = w.Write([]byte(`{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"` + id + `","title":"x"}]}}`))
		case "filtered":
			// A 200 that holds no item is not a yes.
			_, _ = w.Write([]byte(`{"MediaContainer":{"size":0}}`))
		case "other-item":
			_, _ = w.Write([]byte(`{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"999999"}]}}`))
		case "not-json":
			_, _ = w.Write([]byte(`<MediaContainer size="1"/>`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakePlex) target() string { return strings.TrimPrefix(p.srv.URL, "http://") }

func (p *fakePlex) asked() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

// posterRequest is a client's request for a poster, its token in a header
// unless the target carries one.
func posterRequest(target, token string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
	return req
}

func TestAccessAsksPlexOncePerTokenAndLibrary(t *testing.T) {
	const grid = "/photo/:/transcode?width=360&height=360&minSize=1&format=jpeg&url=%2Flibrary%2Fmetadata%2F42%2Fthumb%2F1"
	plex := newFakePlex(t)
	now := time.Unix(1_800_000_000, 0)
	a := &Access{Target: plex.target(), Now: func() time.Time { return now }}
	ctx := context.Background()

	// The owner is asked about once, and the answer holds for the library.
	assert.True(t, a.Allowed(ctx, posterRequest(grid, "owner"), 4, 42))
	assert.True(t, a.Allowed(ctx, posterRequest(grid, "owner"), 4, 43))
	require.Equal(t, 1, plex.asked())
	asked := plex.calls[0]
	assert.Equal(t, "/library/metadata/42", asked.URL.Path)
	assert.Empty(t, asked.URL.RawQuery, "the token travels in a header, never in the URL Plex logs")
	assert.Equal(t, "owner", asked.Header.Get("X-Plex-Token"))
	assert.Empty(t, asked.Header.Get("X-Plex-Container-Size"), "the item itself is asked for: its presence in the answer is the yes")

	// Another library is another question.
	assert.True(t, a.Allowed(ctx, posterRequest(grid, "owner"), 5, 77))
	assert.Equal(t, 2, plex.asked())

	// A refused client is refused, and not asked about again at once.
	assert.False(t, a.Allowed(ctx, posterRequest(grid, "guest"), 4, 42))
	assert.False(t, a.Allowed(ctx, posterRequest(grid, "guest"), 4, 43))
	assert.Equal(t, 3, plex.asked())

	// No token is no, without asking.
	assert.False(t, a.Allowed(ctx, posterRequest(grid, ""), 4, 42))
	assert.Equal(t, 3, plex.asked())

	// The token in the query is the token.
	assert.True(t, a.Allowed(ctx, posterRequest(grid+"&X-Plex-Token=owner", ""), 4, 44))
	assert.Equal(t, 3, plex.asked(), "the same token, already answered for this library")

	// A refusal is asked again after a minute, a yes after ten.
	now = now.Add(61 * time.Second)
	assert.False(t, a.Allowed(ctx, posterRequest(grid, "guest"), 4, 42))
	assert.Equal(t, 4, plex.asked())
	assert.True(t, a.Allowed(ctx, posterRequest(grid, "owner"), 4, 42))
	assert.Equal(t, 4, plex.asked())
	now = now.Add(10 * time.Minute)
	assert.True(t, a.Allowed(ctx, posterRequest(grid, "owner"), 4, 42))
	assert.Equal(t, 5, plex.asked())
}

// A Plex that does not answer is a no that is not remembered: the next
// request asks again.
func TestAccessDoesNotRememberAPlexThatDidNotAnswer(t *testing.T) {
	plex := newFakePlex(t)
	target := plex.target()
	plex.srv.Close()
	a := &Access{Target: target}
	req := posterRequest("/photo/:/transcode?width=360&height=360&url=%2Flibrary%2Fmetadata%2F42%2Fthumb%2F1", "owner")
	assert.False(t, a.Allowed(context.Background(), req, 4, 42))
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.Empty(t, a.answers)
}

// Plex's yes is the item in its answer, not the status alone: a 200 that
// holds no item, another item, or nothing that can be read is a no.
func TestAccessTakesOnlyTheItemItselfForAYes(t *testing.T) {
	plex := newFakePlex(t)
	a := &Access{Target: plex.target()}
	const grid = "/photo/:/transcode?width=360&height=360&url=%2Flibrary%2Fmetadata%2F42%2Fthumb%2F1"
	for _, token := range []string{"filtered", "other-item", "not-json"} {
		assert.False(t, a.Allowed(context.Background(), posterRequest(grid, token), 4, 42), token)
	}
	assert.True(t, a.Allowed(context.Background(), posterRequest(grid, "owner"), 4, 42))
}
