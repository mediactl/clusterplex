package plexposters

import (
	"bytes"
	"context"
	"image/jpeg"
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
	for _, path := range []string{"/art/missing/u/poster", "/art/html/u/poster", "/art/broken/u/poster", "/art/huge/u/poster"} {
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
