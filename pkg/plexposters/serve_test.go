package plexposters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// regularURL is the URL Plex downloaded item n's regular poster from, as
// clustarr's provider hands it over.
func regularURL(n int) string { return fmt.Sprintf("https://c.example/art/movie/u%d/poster?v=abc", n) }

// thumbOfItem is item n's user_thumb_url once Plex has downloaded that
// poster: the agent, then the SHA-1 of the URL.
func thumbOfItem(n int) string {
	return "metadata://posters/tv.plex.agents.custom.clustarr.movie_" + nameOf(regularURL(n))
}

// rig is a server over a fake Plex, a fake clustarr /art and a pairing
// list of items 1..n, each showing its downloaded poster in section 4.
type rig struct {
	server *Server
	plex   *fakePlex
	art    *fakeArt
	pairs  *Pairs
	thumbs map[int64]string
	mu     sync.Mutex
	reg    *prometheus.Registry
}

func newRig(t *testing.T, n int) *rig {
	t.Helper()
	g := &rig{plex: newFakePlex(t), art: newFakeArt(t), thumbs: map[int64]string{}, reg: prometheus.NewRegistry()}
	list := `{"posters":[`
	for i := 1; i <= n; i++ {
		if i > 1 {
			list += ","
		}
		list += fmt.Sprintf(`{"url":%q,"compact":"/art/ok/u%d/poster?size=compact&v=def"}`, regularURL(i), i)
		g.thumbs[int64(i)] = thumbOfItem(i)
	}
	list += `]}`
	lists := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, list) }))
	t.Cleanup(lists.Close)
	g.pairs = &Pairs{URL: lists.URL, Logger: slog.New(slog.DiscardHandler)}
	require.NoError(t, g.pairs.Refresh(context.Background()))
	g.server = &Server{
		Rules: []Rule{{MaxWidth: 450}},
		Row: func(_ context.Context, id int64) (string, int64, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			return g.thumbs[id], 4, nil
		},
		Pairs:   g.pairs,
		Access:  &Access{Target: g.plex.target()},
		Twins:   &Twins{URL: g.art.srv.URL},
		Metrics: NewMetrics(g.reg),
		Logger:  slog.New(slog.DiscardHandler),
	}
	return g
}

func (g *rig) answers(result string) float64 {
	return testutil.ToFloat64(g.server.Metrics.answers.WithLabelValues(result))
}

// gridRequest is what Plex for iOS sends for item's poster in a grid.
func gridRequest(item int, more, token string) *http.Request {
	return posterRequest(fmt.Sprintf("/photo/:/transcode?width=360&height=360&minSize=1&format=jpeg&url=%%2Flibrary%%2Fmetadata%%2F%d%%2Fthumb%%2F1700000000%s", item, more), token)
}

// The answer is Plex's for the same request (talos, PMS 1.43.5,
// 2026-11-28): 200, X-Plex-Protocol, an image/jpeg of a known length,
// three days of caching and no validator; the image covers the box asked
// for, or fits inside it without minSize=1.
func TestTheServerAnswersAsPlexDoes(t *testing.T) {
	g := newRig(t, 3)
	resp, claimed := g.server.Divert(context.Background(), gridRequest(1, "", "owner"))
	require.True(t, claimed)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, 1, resp.ProtoMajor)
	assert.Equal(t, 1, resp.ProtoMinor)
	assert.Equal(t, "1.0", resp.Header.Get("X-Plex-Protocol"))
	assert.Equal(t, "image/jpeg", resp.Header.Get("Content-Type"))
	assert.Equal(t, "max-age=259200", resp.Header.Get("Cache-Control"))
	assert.Empty(t, resp.Header.Get("ETag"))
	assert.Empty(t, resp.Header.Get("Last-Modified"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.EqualValues(t, len(body), resp.ContentLength)
	assert.Equal(t, fmt.Sprint(len(body)), resp.Header.Get("Content-Length"))
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
	require.NoError(t, err)
	assert.Equal(t, 360, cfg.Width)
	assert.Equal(t, 540, cfg.Height)

	// A season list's request fits the box.
	fit := posterRequest("/photo/:/transcode?width=360&height=360&minSize=0&format=jpeg&url=%2Flibrary%2Fmetadata%2F2%2Fthumb%2F1700000000", "owner")
	resp, claimed = g.server.Divert(context.Background(), fit)
	require.True(t, claimed)
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	cfg, err = jpeg.DecodeConfig(bytes.NewReader(body))
	require.NoError(t, err)
	assert.Equal(t, 240, cfg.Width)
	assert.Equal(t, 360, cfg.Height)

	// The token in the query and no format at all are served the same.
	query := posterRequest("/photo/:/transcode?width=300&height=450&url=%2Flibrary%2Fmetadata%2F3%2Fthumb%2F5&X-Plex-Token=owner&X-Plex-Platform=Chrome", "")
	_, claimed = g.server.Divert(context.Background(), query)
	assert.True(t, claimed)
	assert.EqualValues(t, 3, g.answers(answerServed))
}

// Every doubt leaves the request to Plex. Each case changes one thing from
// the request that is served.
func TestTheServerDeclines(t *testing.T) {
	for _, tc := range []struct {
		name   string
		req    func() *http.Request
		change func(g *rig)
		want   string
	}{
		{"a background is not a poster", func() *http.Request {
			return posterRequest("/photo/:/transcode?width=360&height=360&minSize=1&format=jpeg&url=%2Flibrary%2Fmetadata%2F1%2Fart%2F5", "owner")
		}, nil, answerNotPoster},
		{"a parameter the server does not know", func() *http.Request { return gridRequest(1, "&blur=20", "owner") }, nil, answerParams},
		{"a PNG is asked for", func() *http.Request {
			return posterRequest("/photo/:/transcode?width=360&height=360&minSize=1&format=png&url=%2Flibrary%2Fmetadata%2F1%2Fthumb%2F5", "owner")
		}, nil, answerFormat},
		{"no height", func() *http.Request {
			return posterRequest("/photo/:/transcode?width=360&minSize=1&url=%2Flibrary%2Fmetadata%2F1%2Fthumb%2F5", "owner")
		}, nil, answerSize},
		{"an upscale the server does not know", func() *http.Request { return gridRequest(1, "&upscale=2", "owner") }, nil, answerSize},
		{"a minSize the server does not know", func() *http.Request {
			return posterRequest("/photo/:/transcode?width=360&height=360&minSize=2&format=jpeg&url=%2Flibrary%2Fmetadata%2F1%2Fthumb%2F5", "owner")
		}, nil, answerSize},
		// A panic on the way to an answer is a request left to Plex, never
		// the manager's death, which is Plex's.
		{
			"reading the row panics", func() *http.Request { return gridRequest(1, "", "owner") },
			func(g *rig) {
				g.server.Row = func(context.Context, int64) (string, int64, error) { panic("boom") }
			}, answerPanic,
		},
		{"a large poster", func() *http.Request {
			return posterRequest("/photo/:/transcode?width=600&height=900&minSize=1&url=%2Flibrary%2Fmetadata%2F1%2Fthumb%2F5", "owner")
		}, nil, answerLarge},
		{
			"the row is on a poster the user picked", func() *http.Request { return gridRequest(1, "", "owner") },
			func(g *rig) { g.thumbs[1] = "upload://posters/abc" }, answerRow,
		},
		{"the row is not there", func() *http.Request { return gridRequest(99, "", "owner") }, nil, answerRow},
		{
			"the row cannot be read", func() *http.Request { return gridRequest(1, "", "owner") },
			func(g *rig) {
				g.server.Row = func(context.Context, int64) (string, int64, error) { return "", 0, errors.New("down") }
			}, answerRow,
		},
		// The regular poster changed after the list was read: the row names
		// the new poster's URL, which the list does not hold yet. Never the
		// old twin.
		{
			"the poster changed since the list was read", func() *http.Request { return gridRequest(1, "", "owner") },
			func(g *rig) {
				g.thumbs[1] = "metadata://posters/tv.plex.agents.custom.clustarr.movie_" + nameOf("https://c.example/art/movie/u1/poster?v=NEW")
			}, answerUnpaired,
		},
		{"the client sent no token", func() *http.Request { return gridRequest(1, "", "") }, nil, answerNoToken},
		{"Plex would not show this client the item", func() *http.Request { return gridRequest(1, "", "guest") }, nil, answerDenied},
		{
			"clustarr does not have the twin", func() *http.Request { return gridRequest(1, "", "owner") },
			func(g *rig) { g.server.Twins = &Twins{URL: g.art.srv.URL + "/nowhere"} }, answerBytes,
		},
		{
			"clustarr is slower than the budget", func() *http.Request { return gridRequest(1, "", "owner") },
			func(g *rig) { g.art.delay = 200 * time.Millisecond; g.server.Budget = 20 * time.Millisecond }, answerTime,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, 1)
			if tc.change != nil {
				tc.change(g)
			}
			resp, claimed := g.server.Divert(context.Background(), tc.req())
			assert.False(t, claimed)
			assert.Nil(t, resp)
			assert.EqualValues(t, 1, g.answers(tc.want))
			assert.Zero(t, g.answers(answerServed))
		})
	}
}

// A request that is not to the photo transcoder is neither claimed nor
// counted.
func TestTheServerLeavesOtherRequestsAlone(t *testing.T) {
	g := newRig(t, 1)
	_, claimed := g.server.Divert(context.Background(), posterRequest("/library/metadata/1", "owner"))
	assert.False(t, claimed)
	n, err := testutil.GatherAndCount(g.reg, "clusterplex_poster_answers_total")
	require.NoError(t, err)
	assert.Zero(t, n)
}

// Serving does not blind the observer: a served and a declined request are
// both still counted by what clients ask for.
func TestTheServerStillFeedsTheObserver(t *testing.T) {
	g := newRig(t, 1)
	o := &Observer{Metrics: g.server.Metrics, Logger: slog.New(slog.DiscardHandler)}
	g.server.Observer = o
	_, claimed := g.server.Divert(context.Background(), gridRequest(1, "", "owner"))
	require.True(t, claimed)
	_, claimed = g.server.Divert(context.Background(), gridRequest(1, "", "guest"))
	require.False(t, claimed)
	assert.Len(t, o.queue, 2)
}

// A phone's grid asks for about seventy posters at once. On a cold cache
// every one is answered: a request declined for time would be the regular
// poster, kept by the phone for three days beside compact neighbours.
func TestAGridsBurstIsAllServed(t *testing.T) {
	g := newRig(t, 70)
	g.art.delay = 20 * time.Millisecond
	// The budget's own length is proven against a real Plex pod; here the
	// machine's speed (and the race detector's) is taken out of it.
	g.server.Budget = time.Minute
	var wg sync.WaitGroup
	for i := 1; i <= 70; i++ {
		wg.Go(func() {
			resp, claimed := g.server.Divert(context.Background(), gridRequest(i, "", "owner"))
			if assert.True(t, claimed, "item %d", i) {
				_ = resp.Body.Close()
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 70, g.answers(answerServed))
	assert.LessOrEqual(t, g.plex.asked(), 70)
}
