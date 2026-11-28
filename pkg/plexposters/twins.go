package plexposters

import (
	"bytes"
	"container/list"
	"context"
	"image/jpeg"
	"io"
	"net/http"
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
	// twinTimeout bounds fetching and scaling one twin, whoever waits.
	twinTimeout = 10 * time.Second
	// twinsAtOnce is how many twins are fetched and scaled at a time. A
	// phone's grid asks for seventy at once; each costs tens of
	// milliseconds of one core and a few MiB while it is made, and the
	// manager shares its pod with Plex.
	twinsAtOnce = 4
)

// Twins fetches compact posters from clustarr's UI and keeps the scaled
// answers, so a grid asked for twice costs clustarr and the scaler once.
type Twins struct {
	// URL is clustarr UI's URL.
	URL  string
	HTTP *http.Client
	// MaxBytes bounds the answers kept; 0 is 64 MiB.
	MaxBytes int

	once sync.Once
	slot chan struct{} // twinsAtOnce of them

	mu     sync.Mutex
	kept   map[twinKey]*list.Element // of *twinEntry, front the latest used
	order  *list.List
	bytes  int
	flight map[twinKey]*twinCall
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

// twinCall is one fetch others wait on.
type twinCall struct {
	done chan struct{}
	body []byte
	ok   bool
}

// Answer is the twin at path scaled for that box, as a JPEG. Callers asking
// for the same answer while one is being made wait for that one, each for
// as long as its own ctx allows; the making itself does not stop when a
// caller leaves. Anything that goes wrong is false.
func (t *Twins) Answer(ctx context.Context, path string, boxW, boxH int, cover bool) ([]byte, bool) {
	key := twinKey{path: path, boxW: boxW, boxH: boxH, cover: cover}
	t.mu.Lock()
	if t.kept == nil {
		t.kept, t.order, t.flight = map[twinKey]*list.Element{}, list.New(), map[twinKey]*twinCall{}
	}
	if el, ok := t.kept[key]; ok {
		t.order.MoveToFront(el)
		body := el.Value.(*twinEntry).body
		t.mu.Unlock()
		return body, true
	}
	call, flying := t.flight[key]
	if !flying {
		call = &twinCall{done: make(chan struct{})}
		t.flight[key] = call
		go t.make(key, call)
	}
	t.mu.Unlock()
	select {
	case <-call.done:
		return call.body, call.ok
	case <-ctx.Done():
		return nil, false
	}
}

// make fetches and scales one answer, keeps it, and wakes who waits.
func (t *Twins) make(key twinKey, call *twinCall) {
	t.once.Do(func() { t.slot = make(chan struct{}, twinsAtOnce) })
	t.slot <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), twinTimeout)
	call.body, call.ok = t.fetch(ctx, key)
	cancel()
	<-t.slot
	t.mu.Lock()
	delete(t.flight, key)
	if call.ok {
		t.keep(key, call.body)
	}
	t.mu.Unlock()
	close(call.done)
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

func (t *Twins) fetch(ctx context.Context, key twinKey) ([]byte, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(t.URL, "/")+key.path, nil)
	if err != nil {
		return nil, false
	}
	client := t.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/jpeg") {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTwinBody+1))
	if err != nil || len(raw) > maxTwinBody {
		return nil, false
	}
	src, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	body, err := Scaled(src, key.boxW, key.boxH, key.cover)
	if err != nil {
		return nil, false
	}
	return body, true
}
