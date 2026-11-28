package plexposters

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// posterJPEG is a w x h poster as clustarr stores one.
func posterJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, gradient(w, h), &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

// fakeArt is clustarr's /art: a compact poster under /art/ok/..., and one
// wrong answer per other path. It counts what it serves.
type fakeArt struct {
	served atomic.Int64
	delay  time.Duration
	srv    *httptest.Server
	// elsewhere is where /art/elsewhere/ redirects to.
	elsewhere string
}

// sized is a baseline JPEG with the size in its frame header rewritten.
func sized(jpg []byte, w, h int) []byte {
	out := bytes.Clone(jpg)
	i := bytes.Index(out, []byte{0xFF, 0xC0})
	out[i+5], out[i+6] = byte(h>>8), byte(h)
	out[i+7], out[i+8] = byte(w>>8), byte(w)
	return out
}

func newFakeArt(t *testing.T) *fakeArt {
	t.Helper()
	a := &fakeArt{}
	poster := posterJPEG(t, 500, 750)
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.served.Add(1)
		if a.delay > 0 {
			time.Sleep(a.delay)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/art/ok/"):
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(poster)
		case strings.HasPrefix(r.URL.Path, "/art/html/"):
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write(poster)
		case strings.HasPrefix(r.URL.Path, "/art/broken/"):
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("not a jpeg"))
		case strings.HasPrefix(r.URL.Path, "/art/giant/"):
			// A JPEG that says it is 20000 x 20000: decoding it would take
			// gigabytes of the Plex pod's memory.
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(sized(poster, 20000, 20000))
		case strings.HasPrefix(r.URL.Path, "/art/down/"):
			w.WriteHeader(http.StatusServiceUnavailable)
		case strings.HasPrefix(r.URL.Path, "/art/elsewhere/"):
			http.Redirect(w, r, a.elsewhere, http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/art/huge/"):
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(make([]byte, maxTwinBody+1))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func sizeOf(t *testing.T, body []byte) (int, int) {
	t.Helper()
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
	require.NoError(t, err)
	return cfg.Width, cfg.Height
}

func TestTwinsFetchOnceAndScaleOncePerSize(t *testing.T) {
	art := newFakeArt(t)
	art.delay = 20 * time.Millisecond
	twins := &Twins{URL: art.srv.URL}
	ctx := context.Background()
	const path = "/art/ok/u/poster?size=compact&v=abc"

	// A grid's worth of clients asking for the same poster make one fetch.
	var wg sync.WaitGroup
	for range 70 {
		wg.Go(func() {
			body, ok := twins.Answer(ctx, path, 360, 360, true)
			if assert.True(t, ok) {
				w, h := sizeOf(t, body)
				assert.Equal(t, 360, w)
				assert.Equal(t, 540, h)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, art.served.Load())

	// Asked again it is at hand; another size is another answer, and both
	// are kept.
	_, ok := twins.Answer(ctx, path, 360, 360, true)
	require.True(t, ok)
	body, ok := twins.Answer(ctx, path, 360, 360, false)
	require.True(t, ok)
	w, h := sizeOf(t, body)
	assert.Equal(t, 240, w)
	assert.Equal(t, 360, h)
	_, _ = twins.Answer(ctx, path, 360, 360, true)
	_, _ = twins.Answer(ctx, path, 360, 360, false)
	assert.EqualValues(t, 2, art.served.Load())
}

func TestTwinsRefuseWhatIsNotACompactPoster(t *testing.T) {
	art := newFakeArt(t)
	twins := &Twins{URL: art.srv.URL}
	for _, path := range []string{"/art/missing/u/poster", "/art/html/u/poster", "/art/broken/u/poster", "/art/huge/u/poster", "/art/giant/u/poster"} {
		_, ok := twins.Answer(context.Background(), path, 360, 360, true)
		assert.False(t, ok, path)
	}
	// A failure is not kept: the next request asks clustarr again.
	before := art.served.Load()
	_, _ = twins.Answer(context.Background(), "/art/missing/u/poster", 360, 360, true)
	assert.Equal(t, before+1, art.served.Load())
}

func TestTwinsKeepWithinTheirBound(t *testing.T) {
	art := newFakeArt(t)
	ctx := context.Background()
	probe := &Twins{URL: art.srv.URL}
	one, ok := probe.Answer(ctx, "/art/ok/a/poster", 360, 360, true)
	require.True(t, ok)

	twins := &Twins{URL: art.srv.URL, MaxBytes: len(one) + len(one)/2}
	art.served.Store(0)
	_, _ = twins.Answer(ctx, "/art/ok/a/poster", 360, 360, true)
	_, _ = twins.Answer(ctx, "/art/ok/b/poster", 360, 360, true)
	_, _ = twins.Answer(ctx, "/art/ok/b/poster", 360, 360, true)
	assert.EqualValues(t, 2, art.served.Load(), "the latest is kept")
	_, _ = twins.Answer(ctx, "/art/ok/a/poster", 360, 360, true)
	assert.EqualValues(t, 3, art.served.Load(), "the first went when the second came")
}

// A caller that runs out of time leaves; the answer is still made and kept
// for the next one.
func TestTwinsALeavingCallerDoesNotStopTheAnswer(t *testing.T) {
	art := newFakeArt(t)
	art.delay = 100 * time.Millisecond
	twins := &Twins{URL: art.srv.URL}
	const path = "/art/ok/u/poster"

	short, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, ok := twins.Answer(short, path, 360, 360, true)
	assert.False(t, ok)
	assert.Less(t, time.Since(start), 80*time.Millisecond)

	_, ok = twins.Answer(context.Background(), path, 360, 360, true)
	assert.True(t, ok)
	assert.EqualValues(t, 1, art.served.Load())
}

// A twin is fetched from clustarr's UI and nowhere else: a path that is
// not under /art is not asked for at all, and a redirect is not followed.
func TestTwinsFetchOnlyFromClustarrsArt(t *testing.T) {
	art := newFakeArt(t)
	other := newFakeArt(t)
	art.elsewhere = other.srv.URL + "/art/ok/u/poster"
	twins := &Twins{URL: art.srv.URL}
	ctx := context.Background()

	for _, path := range []string{"%2Fart%2F@evil.example/art/x?size=compact", "//evil.example/art/x", "art/ok/u/poster", "/plex/compact-posters"} {
		_, ok := twins.Answer(ctx, path, 360, 360, true)
		assert.False(t, ok, path)
	}
	assert.Zero(t, art.served.Load(), "nothing outside /art is asked for")

	_, ok := twins.Answer(ctx, "/art/elsewhere/u/poster", 360, 360, true)
	assert.False(t, ok)
	assert.Zero(t, other.served.Load(), "a redirect is not followed")
}

// A twin smaller than what the box asks of it is not an answer: Plex would
// scale its own, larger poster to the box, and the client would get a
// smaller image than it asked for.
func TestTwinsDeclineABoxLargerThanTheTwin(t *testing.T) {
	art := newFakeArt(t)
	twins := &Twins{URL: art.srv.URL}
	_, ok := twins.Answer(context.Background(), "/art/ok/u/poster", 360, 5000, true)
	assert.False(t, ok)
	_, ok = twins.Answer(context.Background(), "/art/ok/u/poster", 600, 900, false)
	assert.False(t, ok)
	_, ok = twins.Answer(context.Background(), "/art/ok/u/poster", 500, 750, true)
	assert.True(t, ok, "the twin at its own size is an answer")
}

// Work nobody waits for is not done: a grid scrolled past leaves no queue
// for the next request to wait behind.
func TestTwinsSkipWhatNobodyWaitsFor(t *testing.T) {
	art := newFakeArt(t)
	art.delay = 150 * time.Millisecond
	twins := &Twins{URL: art.srv.URL}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()
			_, _ = twins.Answer(ctx, fmt.Sprintf("/art/ok/u%d/poster", i), 360, 360, true)
		})
	}
	wg.Wait()
	start := time.Now()
	_, ok := twins.Answer(context.Background(), "/art/ok/fresh/poster", 360, 360, true)
	assert.True(t, ok)
	assert.Less(t, time.Since(start), 2*time.Second, "not queued behind the forty that left")
	assert.LessOrEqual(t, art.served.Load(), int64(twinsAtOnce+1), "only what was already being made, and the fresh one")
}

// A clustarr that is failing is not asked for every poster of every grid:
// after three failures in a row the twins are declined at once for half a
// minute, then tried again.
func TestTwinsStopAskingAClustarrThatIsDown(t *testing.T) {
	art := newFakeArt(t)
	now := time.Unix(1_800_000_000, 0)
	var mu sync.Mutex
	twins := &Twins{URL: art.srv.URL, Logger: slog.New(slog.DiscardHandler), Now: func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}}
	ctx := context.Background()
	for i := range 10 {
		_, ok := twins.Answer(ctx, fmt.Sprintf("/art/down/u%d/poster", i), 360, 360, true)
		assert.False(t, ok)
	}
	assert.EqualValues(t, 3, art.served.Load())
	_, ok := twins.Answer(ctx, "/art/ok/u/poster", 360, 360, true)
	assert.False(t, ok, "declined at once while it is down")

	mu.Lock()
	now = now.Add(31 * time.Second)
	mu.Unlock()
	_, ok = twins.Answer(ctx, "/art/ok/u/poster", 360, 360, true)
	assert.True(t, ok, "tried again after half a minute")
	// A twin that is merely not there is not clustarr being down.
	for i := range 10 {
		_, _ = twins.Answer(ctx, fmt.Sprintf("/art/missing/u%d/poster", i), 360, 360, true)
	}
	_, ok = twins.Answer(ctx, "/art/ok/v/poster", 360, 360, true)
	assert.True(t, ok)
}
