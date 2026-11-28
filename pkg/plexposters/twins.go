package plexposters

import (
	"bytes"
	"container/list"
	"context"
	"fmt"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// defaultTwinBytes bounds the answers kept: about a thousand phone-grid
	// posters.
	defaultTwinBytes = 64 << 20
	// maxTwinBody caps a compact poster read from clustarr (500 x 750 at
	// most, a few hundred KiB).
	maxTwinBody = 4 << 20
	// maxTwinW and maxTwinH bound the size a twin may say it is before it
	// is decoded: a header can claim 65535 x 65535, which is gigabytes.
	maxTwinW, maxTwinH = 2000, 3000
	// twinTimeout bounds fetching and scaling one twin, whoever waits.
	twinTimeout = 10 * time.Second
	// twinsAtOnce is how many twins are fetched and scaled at a time. A
	// phone's grid asks for seventy at once; each costs tens of
	// milliseconds of one core and a few MiB while it is made, and the
	// manager shares its pod with Plex.
	twinsAtOnce = 4
	// maxFlights is how many answers may be waited for at once; one more
	// is declined.
	maxFlights = 256
	// downAfter failures in a row, clustarr is taken to be down and twins
	// are declined at once for downFor.
	downAfter = 3
	downFor   = 30 * time.Second
)

// Twins fetches compact posters from clustarr's UI and keeps the scaled
// answers, so a grid asked for twice costs clustarr and the scaler once.
type Twins struct {
	// URL is clustarr UI's URL.
	URL string
	// HTTP fetches; nil is a client of its own. Redirects are never
	// followed: a twin comes from clustarr's /art or not at all.
	HTTP *http.Client
	// MaxBytes bounds the answers kept; 0 is 64 MiB.
	MaxBytes int
	// Logger says when clustarr goes down and comes back. May be nil.
	Logger *slog.Logger
	// Now is the clock. Nil is the wall clock.
	Now func() time.Time

	once   sync.Once
	slot   chan struct{} // twinsAtOnce of them
	base   *url.URL      // URL parsed; nil when it does not parse
	client *http.Client

	mu     sync.Mutex
	kept   map[twinKey]*list.Element // of *twinEntry, front the latest used
	order  *list.List
	bytes  int
	flight map[twinKey]*twinCall
	// fails counts failures in a row; down is until when twins are
	// declined at once.
	fails int
	down  time.Time
}

// twinKey is one answer: a twin (its path carries its digest), the box and
// how the box is filled.
type twinKey struct {
	path       string
	boxW, boxH int
	cover      bool
}

type twinEntry struct {
	key  twinKey
	body []byte
}

// twinCall is one making others wait on. waiters is guarded by Twins.mu.
type twinCall struct {
	done    chan struct{}
	waiters int
	body    []byte
	ok      bool
}

func (t *Twins) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Twins) init() {
	t.once.Do(func() {
		t.slot = make(chan struct{}, twinsAtOnce)
		t.kept, t.order, t.flight = map[twinKey]*list.Element{}, list.New(), map[twinKey]*twinCall{}
		if u, err := url.Parse(t.URL); err == nil && u.Host != "" {
			t.base = u
		}
		client := http.Client{}
		if t.HTTP != nil {
			client = *t.HTTP
		}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		t.client = &client
	})
}

// Answer is the twin at path scaled for that box, as a JPEG. Callers asking
// for the same answer while one is being made wait for that one, each for
// as long as its own ctx allows. An answer being made is finished and kept
// even when its callers leave; one still waiting its turn that nobody
// waits for any more is not made. Anything that goes wrong is false.
func (t *Twins) Answer(ctx context.Context, path string, boxW, boxH int, cover bool) ([]byte, bool) {
	t.init()
	if !strings.HasPrefix(path, "/art/") || t.base == nil {
		return nil, false
	}
	key := twinKey{path: path, boxW: boxW, boxH: boxH, cover: cover}
	t.mu.Lock()
	if el, ok := t.kept[key]; ok {
		t.order.MoveToFront(el)
		body := el.Value.(*twinEntry).body
		t.mu.Unlock()
		return body, true
	}
	if t.now().Before(t.down) {
		t.mu.Unlock()
		return nil, false
	}
	call, flying := t.flight[key]
	if !flying {
		if len(t.flight) >= maxFlights {
			t.mu.Unlock()
			return nil, false
		}
		call = &twinCall{done: make(chan struct{})}
		t.flight[key] = call
		go t.make(key, call)
	}
	call.waiters++
	t.mu.Unlock()
	select {
	case <-call.done:
		return call.body, call.ok
	case <-ctx.Done():
		t.mu.Lock()
		call.waiters--
		t.mu.Unlock()
		return nil, false
	}
}

// make fetches and scales one answer in its turn, keeps it, and wakes who
// waits. A panic in it is a failed answer, not the manager's death.
func (t *Twins) make(key twinKey, call *twinCall) {
	t.slot <- struct{}{}
	var down bool
	defer func() {
		if p := recover(); p != nil {
			call.body, call.ok = nil, false
			if t.Logger != nil {
				t.Logger.Error("compact posters: making a compact poster panicked", "panic", fmt.Sprint(p))
			}
		}
		t.mu.Lock()
		delete(t.flight, key)
		if call.ok {
			t.keep(key, call.body)
		}
		t.note(call.ok, down)
		t.mu.Unlock()
		<-t.slot
		close(call.done)
	}()
	t.mu.Lock()
	wanted := call.waiters > 0
	t.mu.Unlock()
	if !wanted {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), twinTimeout)
	defer cancel()
	call.body, call.ok, down = t.fetch(ctx, key)
}

// note counts what a making came to: clustarr not answering downAfter
// times in a row stops the asking for downFor. The caller holds mu.
func (t *Twins) note(ok, down bool) {
	switch {
	case ok:
		if t.fails >= downAfter && t.Logger != nil {
			t.Logger.Info("compact posters: clustarr serves compact posters again")
		}
		t.fails = 0
	case down:
		t.fails++
		if t.fails == downAfter {
			t.down = t.now().Add(downFor)
			if t.Logger != nil {
				t.Logger.Warn("compact posters: clustarr is not serving compact posters; poster requests are left to Plex",
					"retry_in", downFor.String())
			}
		} else if t.fails > downAfter {
			// Still down at a retry: wait again, without another line.
			t.down = t.now().Add(downFor)
		}
	}
}

// keep stores an answer and lets the least recently used go past the bound.
// The caller holds mu.
func (t *Twins) keep(key twinKey, body []byte) {
	limit := t.MaxBytes
	if limit <= 0 {
		limit = defaultTwinBytes
	}
	t.kept[key] = t.order.PushFront(&twinEntry{key: key, body: body})
	t.bytes += len(body)
	for t.bytes > limit && t.order.Len() > 1 {
		last := t.order.Back()
		e := last.Value.(*twinEntry)
		t.order.Remove(last)
		delete(t.kept, e.key)
		t.bytes -= len(e.body)
	}
}

// fetch is one twin from clustarr, scaled. down is clustarr not answering
// (no connection, no answer in time, a 5xx), as against a twin that is not
// there or is not a poster.
func (t *Twins) fetch(ctx context.Context, key twinKey) (body []byte, ok, down bool) {
	// The path is put on the UI's own URL as a path, never joined as text:
	// whatever it holds, the host asked is clustarr's.
	u := *t.base
	path, query, _ := strings.Cut(key.path, "?")
	u.Path, u.RawPath, u.RawQuery, u.Fragment = strings.TrimSuffix(t.base.Path, "/")+path, "", query, ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, false, false
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, false, true
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusInternalServerError {
		return nil, false, true
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/jpeg") {
		return nil, false, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTwinBody+1))
	if err != nil {
		return nil, false, true
	}
	if len(raw) > maxTwinBody {
		return nil, false, false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width > maxTwinW || cfg.Height > maxTwinH {
		return nil, false, false
	}
	// A box that asks more of the twin than it has is Plex's to answer,
	// from its own, larger poster.
	if w, h := boxSize(cfg.Width, cfg.Height, key.boxW, key.boxH, key.cover); w == 0 || w > cfg.Width || h > cfg.Height {
		return nil, false, false
	}
	src, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, false, false
	}
	body, err = Scaled(src, key.boxW, key.boxH, key.cover)
	if err != nil {
		return nil, false, false
	}
	return body, true, false
}
