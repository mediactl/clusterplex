package relay_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/mediactl/clusterplex/pkg/plexsession"
	"github.com/mediactl/clusterplex/pkg/remoteexec"
	"github.com/mediactl/clusterplex/pkg/video"
	"github.com/mediactl/clusterplex/pkg/video/internal/netcut"
	"github.com/mediactl/clusterplex/pkg/video/relay"
	pb "github.com/mediactl/clusterplex/proto"
	"github.com/mediactl/clusterplex/proto/videopb"
)

// worker is a scripted pool pod: it refuses with a code, or accepts and
// runs its script while it gathers what the relay streams in.
type worker struct {
	videopb.UnimplementedVideoServer
	refuse codes.Code
	run    func(ctx context.Context, send func(*videopb.Down) error) error

	mu    sync.Mutex
	job   []byte // the Job as it arrived, marshalled
	input bytes.Buffer
	eof   chan struct{}
}

func (w *worker) Convert(stream videopb.Video_ConvertServer) error {
	up, err := stream.Recv()
	if err != nil {
		return err
	}
	b, _ := proto.Marshal(up.GetJob())
	w.mu.Lock()
	w.job = b
	w.mu.Unlock()
	if w.refuse != codes.OK {
		return status.Error(w.refuse, "refused by the script")
	}
	if err := stream.SendHeader(metadata.Pairs(video.AcceptedHeader, "1")); err != nil {
		return err
	}
	go func() {
		for {
			up, err := stream.Recv()
			if err != nil {
				return
			}
			if c := up.GetInput(); c != nil {
				w.mu.Lock()
				w.input.Write(c.GetData())
				w.mu.Unlock()
				if c.GetEof() && w.eof != nil {
					close(w.eof)
				}
			}
		}
	}()
	return w.run(stream.Context(), stream.Send)
}

// pool serves each worker on its own in-memory listener, named by address.
func pool(t *testing.T, ws map[string]*worker) (remoteexec.WorkerLister, func(context.Context, string) (videopb.VideoClient, io.Closer, error)) {
	t.Helper()
	lis := map[string]*bufconn.Listener{}
	var ready workers
	for _, name := range slices.Sorted(maps.Keys(ws)) {
		w := ws[name]
		l := bufconn.Listen(16 << 20)
		srv := grpc.NewServer()
		videopb.RegisterVideoServer(srv, w)
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(srv.Stop)
		lis[name] = l
		ready = append(ready, remoteexec.Worker{Name: name, Addr: name, Node: "node-of-" + name})
	}
	dial := func(_ context.Context, addr string) (videopb.VideoClient, io.Closer, error) {
		l := lis[addr]
		conn, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return l.DialContext(ctx) }))
		if err != nil {
			return nil, nil, err
		}
		return videopb.NewVideoClient(conn), conn, nil
	}
	return ready, dial
}

type workers []remoteexec.Worker

func (w workers) ListReady(context.Context) ([]remoteexec.Worker, error) { return w, nil }

// pms records what reaches Plex: each request, its token, its body, and for
// a segment list which files the session directory held as it was read.
type pms struct {
	mu      sync.Mutex
	dir     string
	serve   map[string][]byte // GET paths it answers, with the session's token
	calls   []string
	tokens  []string
	lists   []string
	present [][]string
	// slow is served in 64 KiB writes 5 ms apart, as a Live TV session's
	// stream arrives, so a reader is still reading when something happens.
	slow map[string][]byte
	// throttled answers a progress PUT as PMS does while a job is its
	// throttle buffer ahead of the client (finding P).
	throttled atomic.Bool
	// failing answers every progress PUT 500.
	failing atomic.Bool
	// holdProgress answers no progress PUT before the first manifest, as
	// Plex does a live DASH session's (talos, rev 114).
	holdProgress atomic.Bool
	manifested   chan struct{}
	manifestOnce sync.Once
}

// Plex's answers to a progress PUT, as captured (library-hls-play).
const (
	plainAnswer     = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<MediaContainer size=\"0\">\n</MediaContainer>\n"
	throttledAnswer = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<MediaContainer size=\"0\" canThrottle=\"1\">\n</MediaContainer>\n"
)

func (p *pms) snapshot() (calls, lists []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls), slices.Clone(p.lists)
}

func (p *pms) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.holdProgress.Load() && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/progress") {
		select {
		case <-p.manifested:
		case <-r.Context().Done():
			return
		}
	}
	if r.Method == http.MethodGet && r.Header.Get("X-Plex-Token") == "tok" {
		p.mu.Lock()
		b, ok := p.slow[r.URL.Path]
		if ok {
			p.calls = append(p.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		}
		p.mu.Unlock()
		if ok {
			f, _ := w.(http.Flusher)
			for len(b) > 0 {
				n := min(len(b), 64<<10)
				if _, err := w.Write(b[:n]); err != nil {
					return
				}
				if f != nil {
					f.Flush()
				}
				b = b[n:]
				select {
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
			return
		}
	}
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	p.tokens = append(p.tokens, r.Header.Get("X-Plex-Token"))
	if r.Method == http.MethodGet {
		if b, ok := p.serve[r.URL.Path]; ok && r.Header.Get("X-Plex-Token") == "tok" {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/progress") {
		if p.failing.Load() {
			http.Error(w, "gone", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/xml;charset=utf-8")
		w.WriteHeader(http.StatusPartialContent)
		if p.throttled.Load() {
			_, _ = io.WriteString(w, throttledAnswer)
		} else {
			_, _ = io.WriteString(w, plainAnswer)
		}
		return
	}
	if strings.HasSuffix(r.URL.Path, "/manifest") {
		p.manifestOnce.Do(func() { close(p.manifested) })
		p.lists = append(p.lists, string(body))
		ents, _ := os.ReadDir(p.dir)
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		p.present = append(p.present, names)
	}
}

type sink struct {
	mu   sync.Mutex
	logs []*pb.TranscodeLog
}

func (s *sink) Send(m *pb.TranscodeLog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, m)
	return nil
}

func (s *sink) stderr() string {
	var b strings.Builder
	for _, m := range s.logs {
		b.Write(m.GetStderrChunk())
	}
	return b.String()
}

func (s *sink) exit() int32 {
	for _, m := range s.logs {
		if m.GetIsFinished() {
			return m.GetExitCode()
		}
	}
	return -1
}

// counter counts the Lease's Begins and their ends.
type counter struct {
	mu          sync.Mutex
	begun, done int
}

func (c *counter) Begin(context.Context) func() {
	c.mu.Lock()
	c.begun++
	c.mu.Unlock()
	return func() { c.mu.Lock(); c.done++; c.mu.Unlock() }
}

// libraryArgs is the captured library HLS job (pkg/video's fixture).
func libraryArgs(t *testing.T) []string {
	t.Helper()
	return argsOf(t, "library-hls")
}

// argsOf is the captured job of shape's argv (pkg/video's fixture).
func argsOf(t *testing.T, shape string) []string {
	t.Helper()
	f, err := os.Open("../testdata/plex-video-jobs.jsonl")
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 1<<20), 1<<20)
	for s.Scan() {
		var c struct {
			Shape string   `json:"shape"`
			Args  []string `json:"args"`
		}
		require.NoError(t, json.Unmarshal(s.Bytes(), &c))
		if c.Shape == shape {
			return c.Args
		}
	}
	t.Fatalf("no %s fixture", shape)
	return nil
}

type harness struct {
	relay *relay.Relay
	pms   *pms
	req   *pb.ExecRequest
	count *counter
	refs  []video.Reason

	// With a CPU pool (setup2): which pool is asked first, and the pools
	// routed to and passed over ("cpu:ineligible"), in order.
	cpuFirst       bool
	mu             sync.Mutex
	routed, passed []string
}

func (h *harness) seen() (routed, passed []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.routed), slices.Clone(h.passed)
}

// sessionOf is the request's Plex transcode session.
func sessionOf(t *testing.T, h *harness) string {
	t.Helper()
	job, err := video.Parse(h.req.Args, h.req.Env)
	require.NoError(t, err)
	return job.Session
}

// failing is a worker script that ends the stream with a status after the
// accept header and before any output: how a pod answers a source beyond
// its rule (FailedPrecondition) or dies (Aborted, Unavailable).
func failing(code codes.Code, msg string) func(context.Context, func(*videopb.Down) error) error {
	return func(context.Context, func(*videopb.Down) error) error { return status.Error(code, msg) }
}

// setup2 is setup with a CPU pool beside the GPU pool, cpuFirst saying
// which is asked first, recording the pools routed to and passed over and
// the placements.
func setup2(t *testing.T, gpu, cpu map[string]*worker, cpuFirst bool) *harness {
	t.Helper()
	h := setup(t, gpu)
	cl, cd := pool(t, cpu)
	gd := h.relay.Dial
	h.relay.CPU = cl
	h.relay.Dial = func(ctx context.Context, addr string) (videopb.VideoClient, io.Closer, error) {
		if _, ok := cpu[addr]; ok {
			return cd(ctx, addr)
		}
		return gd(ctx, addr)
	}
	h.cpuFirst = cpuFirst
	h.relay.CPUFirst = func(context.Context) bool { return h.cpuFirst }
	h.relay.Routed = func(p string) { h.mu.Lock(); h.routed = append(h.routed, p); h.mu.Unlock() }
	h.relay.PassedOver = func(p, why string) { h.mu.Lock(); h.passed = append(h.passed, p+":"+why); h.mu.Unlock() }
	h.relay.Placements = &relay.Placements{}
	return h
}

func setup(t *testing.T, ws map[string]*worker) *harness {
	t.Helper()
	dir := t.TempDir()
	p := &pms{dir: dir, serve: map[string][]byte{}, manifested: make(chan struct{})}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	lister, dial := pool(t, ws)
	h := &harness{pms: p, count: &counter{}}
	h.relay = &relay.Relay{Logger: slog.New(slog.DiscardHandler),
		Workers: lister, Dial: dial, PMS: plexsession.PMS{Addr: srv.URL, HTTP: srv.Client()}, Count: h.count,
		Refused: func(r video.Reason) { h.refs = append(h.refs, r) },
	}
	h.req = &pb.ExecRequest{TargetBinary: "Plex Transcoder", Args: libraryArgs(t), Env: map[string]string{"X_PLEX_TOKEN": "tok"}, Cwd: dir}
	return h
}

func seg(n int, startS, endS float64, next bool) *videopb.Down {
	us := func(s float64) int64 { return int64(math.Round(s * 1e6)) }
	s := &videopb.Segment{
		Name: video.SegmentName("media-%05d.ts", n), Data: []byte("segment"), StartUs: us(startS), EndUs: us(endS),
		Streams: []*videopb.Span{{Stream: 0, StartUs: us(startS), EndUs: us(endS)}, {Stream: 1, StartUs: us(startS), EndUs: us(endS - 0.08)}},
	}
	if next {
		s.NextStartUs = proto.Int64(us(endS))
	}
	return &videopb.Down{Kind: &videopb.Down_Segment{Segment: s}}
}

func done(msg string, reason video.Reason) *videopb.Down {
	return &videopb.Down{Kind: &videopb.Down_Done{Done: &videopb.Done{Error: msg, Reason: string(reason)}}}
}

func script(downs ...*videopb.Down) func(context.Context, func(*videopb.Down) error) error {
	return func(_ context.Context, send func(*videopb.Down) error) error {
		for _, d := range downs {
			if err := send(d); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestSegmentsLandBeforeTheirLine(t *testing.T) {
	h := setup(t, map[string]*worker{"video-0": {run: script(
		seg(0, 0, 8.008, true), seg(1, 8.008, 16.016, true), seg(2, 16.016, 20.5, false), done("", ""),
	)}})
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s))
	require.EqualValues(t, 0, s.exit(), s.stderr())

	require.Len(t, h.pms.lists, 5, "finished and opened after each segment but the last")
	assert.True(t, strings.HasSuffix(h.pms.lists[1], "#media-00001.ts,8.008000,8.008000,8.008000,8.008000\n"), h.pms.lists[1])
	assert.Equal(t, "media-00000.ts,0.000000,8.008000,7.928000,8.008000\nmedia-00001.ts,8.008000,16.016000,15.936000,16.016000\nmedia-00002.ts,16.016000,20.500000,20.420000,20.500000\n", h.pms.lists[4])
	for i, body := range h.pms.lists {
		for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
			if !strings.HasPrefix(line, "#") {
				assert.Contains(t, h.pms.present[i], strings.Split(line, ",")[0], "list %d names a file not yet in place", i)
			}
		}
	}
	for _, tok := range h.pms.tokens {
		assert.Equal(t, "tok", tok)
	}
	assert.Equal(t, 1, h.count.begun)
	assert.Equal(t, 1, h.count.done)
}

func TestAFileNameOutsidePlexsPatternFailsTheJob(t *testing.T) {
	bad := seg(0, 0, 8, true)
	bad.GetSegment().Name = "../x.ts"
	h := setup(t, map[string]*worker{"video-0": {run: script(bad, done("", ""))}})
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.EqualValues(t, 1, s.exit())
	assert.Contains(t, s.stderr(), `video: worker-error: refusing file name "../x.ts"`)
	_, err := os.Stat(filepath.Join(filepath.Dir(h.req.Cwd), "x.ts"))
	assert.True(t, os.IsNotExist(err))
	assert.Empty(t, h.pms.lists)
}

func TestASegmentOutOfOrderFailsTheJob(t *testing.T) {
	h := setup(t, map[string]*worker{"video-0": {run: script(seg(1, 8, 16, true), done("", ""))}})
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.Contains(t, s.stderr(), "video: worker-error: segment list: segment \"media-00001.ts\" out of order")
}

func TestOnlyPlexsProgressReachesPlex(t *testing.T) {
	progress := func(path, query string) *videopb.Down {
		return &videopb.Down{Kind: &videopb.Down_Progress{Progress: &videopb.Progress{Path: path, Query: query}}}
	}
	h := setup(t, map[string]*worker{"video-0": {run: script(
		progress("", "progress=1.5&size=-1&remaining=60&speed=3.1&vdec_hw_status=1"),
		progress("", "evil=1"), progress("../../library", "progress=1"), done("", ""),
	)}})
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s))
	require.Len(t, h.pms.calls, 1)
	assert.True(t, strings.HasSuffix(h.pms.calls[0], "/progress?progress=1.5&size=-1&remaining=60&speed=3.1&vdec_hw_status=1"), h.pms.calls[0])
	assert.Equal(t, []string{"tok"}, h.pms.tokens)
}

func TestAFullPoolIsRefusedFull(t *testing.T) {
	h := setup(t, map[string]*worker{"video-0": {refuse: codes.ResourceExhausted}, "video-1": {refuse: codes.ResourceExhausted}})
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.EqualValues(t, 1, s.exit())
	assert.Contains(t, s.stderr(), "video: full: ")
	assert.Equal(t, []video.Reason{video.ReasonFull}, h.refs)
	assert.Zero(t, h.count.begun, "a refused job is no conversion")
}

func TestAFullWorkerIsPassedOver(t *testing.T) {
	served := &worker{run: script(seg(0, 0, 8, false), done("", ""))}
	h := setup(t, map[string]*worker{"video-0": {refuse: codes.ResourceExhausted}, "video-1": served, "video-2": {refuse: codes.ResourceExhausted}})
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s))
	assert.EqualValues(t, 0, s.exit(), s.stderr())
	assert.NotEmpty(t, served.job)
}

func TestNoReadyWorkerIsNoPool(t *testing.T) {
	h := setup(t, map[string]*worker{})
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.Contains(t, s.stderr(), "video: no-pool: ")
	assert.Equal(t, []video.Reason{video.ReasonNoPool}, h.refs)
}

func TestAShapeTheWorkerCannotRunIsRefusedShape(t *testing.T) {
	h := setup(t, map[string]*worker{"video-0": {refuse: codes.InvalidArgument}})
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.Contains(t, s.stderr(), "video: shape: ")
}

func TestAWorkerThatDiesMidStreamExitsNonZero(t *testing.T) {
	h := setup(t, map[string]*worker{"video-0": {run: func(ctx context.Context, send func(*videopb.Down) error) error {
		if err := send(seg(0, 0, 8.008, true)); err != nil {
			return err
		}
		return status.Error(codes.Unavailable, "the pod went away")
	}}})
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.EqualValues(t, 1, s.exit())
	assert.Contains(t, s.stderr(), "video: worker-error: ")
	assert.Equal(t, 1, h.count.done, "the conversion is counted out")
	for _, body := range h.pms.lists {
		for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
			if !strings.HasPrefix(line, "#") {
				_, err := os.Stat(filepath.Join(h.req.Cwd, strings.Split(line, ",")[0]))
				assert.NoError(t, err, "a list names a missing file")
			}
		}
	}
}

func TestAStreamedInputIsReadFromPlexWithTheToken(t *testing.T) {
	live := bytes.Repeat([]byte("TS packet bytes."), 64<<10) // 1 MiB
	w := &worker{eof: make(chan struct{})}
	w.run = func(ctx context.Context, send func(*videopb.Down) error) error {
		select {
		case <-w.eof:
		case <-ctx.Done():
			return ctx.Err()
		}
		return send(done("", ""))
	}
	h := setup(t, map[string]*worker{"video-0": w})
	h.pms.serve["/livetv/sessions/abc/index.ts"] = live
	for i, a := range h.req.Args {
		if a == "-i" {
			h.req.Args[i+1] = "http://127.0.0.1:32400/livetv/sessions/abc/index.ts"
		}
	}
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s), s.stderr())
	w.mu.Lock()
	defer w.mu.Unlock()
	assert.True(t, bytes.Equal(live, w.input.Bytes()), "the worker got %d of %d bytes", w.input.Len(), len(live))
	assert.False(t, bytes.Contains(w.job, []byte("livetv/sessions")), "the worker was told the input's URL")
}

func TestACancelledJobIsCancelled(t *testing.T) {
	started := make(chan struct{})
	h := setup(t, map[string]*worker{"video-0": {run: func(ctx context.Context, _ func(*videopb.Down) error) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}})
	var logs bytes.Buffer
	h.relay.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-started; cancel() }()
	s := &sink{}
	require.Error(t, h.relay.Execute(ctx, h.req, s))
	assert.Contains(t, s.stderr(), "video: cancelled: ")
	assert.Equal(t, []video.Reason{video.ReasonCancelled}, h.refs)
	// Plex ends every session this way: said, and no warning.
	assert.Contains(t, logs.String(), "video conversion ended by Plex")
	assert.NotContains(t, logs.String(), `"level":"WARN"`)
}

func TestTheStartupOverheadIsObserved(t *testing.T) {
	h := setup(t, map[string]*worker{"video-0": {run: script(seg(0, 0, 8, false), done("", ""))}})
	clock := time.Unix(1_790_000_000, 0)
	var got []time.Duration
	h.relay.Now = func() time.Time { t := clock; clock = clock.Add(10 * time.Second); return t }
	h.relay.Startup = func(d time.Duration) { got = append(got, d) }
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	assert.Equal(t, []time.Duration{2 * time.Second}, got, "10 s to the first segment, which covers 8 s of input")
}

func TestTheWorkerNeverSeesTheToken(t *testing.T) {
	w := &worker{run: script(done("", ""))}
	h := setup(t, map[string]*worker{"video-0": w})
	h.req.Env["X_PLEX_TOKEN"] = "a-real-looking-token-1234"
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	assert.False(t, bytes.Contains(w.job, []byte("a-real-looking-token-1234")))
	assert.False(t, bytes.Contains(w.job, []byte("127.0.0.1:32400")), "the worker was told a Plex URL")
}

func TestPlexsThrottleAnswerHoldsTheWorker(t *testing.T) {
	// Finding P: PMS answers a progress PUT canThrottle="1" while the job is
	// its throttle buffer ahead of the client. Plex's transcoder then logs
	// sloth mode and makes nothing, PUTting progress without its speed every
	// half second, until a plain answer, when it logs getting back to work.
	progress := &videopb.Down{Kind: &videopb.Down_Progress{Progress: &videopb.Progress{
		Query: "progress=4.6&size=-1&remaining=3767&speed=2.4&vdec_hw_status=0",
	}}}
	h := setup(t, map[string]*worker{"video-0": {run: script(
		progress, seg(0, 0, 8.008, true), seg(1, 8.008, 16.016, false), done("", ""),
	)}})
	h.relay.ThrottlePoll = 20 * time.Millisecond
	h.pms.throttled.Store(true)
	s := &sink{}
	ran := make(chan error, 1)
	go func() { ran <- h.relay.Execute(t.Context(), h.req, s) }()

	puts := func(calls []string) (n int) {
		for _, c := range calls {
			if strings.HasPrefix(c, "PUT ") && strings.Contains(c, "/progress?") {
				n++
			}
		}
		return n
	}
	require.Eventually(t, func() bool { calls, _ := h.pms.snapshot(); return puts(calls) >= 4 }, 5*time.Second, 5*time.Millisecond)
	calls, lists := h.pms.snapshot()
	assert.Empty(t, lists, "no segment is listed while Plex throttles")
	assert.NoFileExists(t, filepath.Join(h.req.Cwd, "media-00000.ts"))
	assert.True(t, slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, "POST ") && strings.HasSuffix(c, "/progress/log?level=3&message=Throttle%20-%20Going%20into%20sloth%20mode.")
	}), "%v", calls)
	assert.True(t, slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasSuffix(c, "/progress?progress=4.6&size=-1&remaining=2147483647&vdec_hw_status=0")
	}), "sloth mode's PUT carries no speed and remaining=2147483647: %v", calls)

	h.pms.throttled.Store(false)
	select {
	case err := <-ran:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the relay stayed held after a plain answer")
	}
	calls, lists = h.pms.snapshot()
	assert.Len(t, lists, 3, "both segments listed once released")
	assert.True(t, slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasSuffix(c, "/progress/log?level=3&message=Throttle%20-%20Getting%20back%20to%20work.")
	}), "%v", calls)
	assert.EqualValues(t, 0, s.exit(), s.stderr())
}

func TestAFailedThrottleAnswerReleasesTheWorker(t *testing.T) {
	// Plex's transcoder carries on past a failed progress PUT; a relay held
	// on a PMS that stopped answering would wedge the job instead.
	progress := &videopb.Down{Kind: &videopb.Down_Progress{Progress: &videopb.Progress{Query: "progress=1&size=-1&remaining=60&speed=2.0&vdec_hw_status=0"}}}
	h := setup(t, map[string]*worker{"video-0": {run: script(progress, seg(0, 0, 8.008, false), done("", ""))}})
	h.relay.ThrottlePoll = 20 * time.Millisecond
	h.pms.throttled.Store(true)
	s := &sink{}
	ran := make(chan error, 1)
	go func() { ran <- h.relay.Execute(t.Context(), h.req, s) }()
	require.Eventually(t, func() bool {
		calls, _ := h.pms.snapshot()
		return slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "sloth") })
	}, 5*time.Second, 5*time.Millisecond)
	h.pms.failing.Store(true)
	select {
	case err := <-ran:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the relay stayed held on failing answers")
	}
	_, lists := h.pms.snapshot()
	assert.Len(t, lists, 1)
}

// shapeArgs is a captured job's argv (pkg/video's fixture).
func shapeArgs(t *testing.T, shape string) []string {
	t.Helper()
	b, err := os.ReadFile("../testdata/plex-video-jobs.jsonl")
	require.NoError(t, err)
	for _, line := range strings.Split(string(b), "\n") {
		var c struct {
			Shape string   `json:"shape"`
			Args  []string `json:"args"`
		}
		if json.Unmarshal([]byte(line), &c) == nil && c.Shape == shape {
			return c.Args
		}
	}
	t.Fatalf("no %s fixture", shape)
	return nil
}

func file(name, data string) *videopb.Down {
	return &videopb.Down{Kind: &videopb.Down_File{File: &videopb.File{Name: name, Data: []byte(data)}}}
}

func manifest(mpd string) *videopb.Down {
	return &videopb.Down{Kind: &videopb.Down_Manifest{Manifest: &videopb.Manifest{Mpd: []byte(mpd)}}}
}

func TestADashConversionLandsItsFilesBeforeItsManifest(t *testing.T) {
	// Finding W: Plex Web's converted DASH, as the remux relay lands it:
	// each file in Plex's session directory, then the MPD POSTed to the
	// job's -manifest_name with the session's token.
	h := setup(t, map[string]*worker{"video-0": {run: script(
		file("init-stream0.m4s", "i0"), file("init-stream1.m4s", "i1"),
		file("chunk-stream0-00001.m4s", "v1"), file("chunk-stream1-00001.m4s", "a1"),
		manifest("<MPD>1</MPD>"), done("", ""),
	)}})
	h.req.Args = shapeArgs(t, "dash-encode")
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s))
	require.EqualValues(t, 0, s.exit(), s.stderr())
	for name, want := range map[string]string{"init-stream0.m4s": "i0", "init-stream1.m4s": "i1", "chunk-stream0-00001.m4s": "v1", "chunk-stream1-00001.m4s": "a1"} {
		b, err := os.ReadFile(filepath.Join(h.req.Cwd, name))
		require.NoError(t, err)
		assert.Equal(t, want, string(b))
	}
	_, lists := h.pms.snapshot()
	require.Equal(t, []string{"<MPD>1</MPD>"}, lists)
	assert.Subset(t, h.pms.present[0], []string{"init-stream0.m4s", "init-stream1.m4s", "chunk-stream0-00001.m4s", "chunk-stream1-00001.m4s"},
		"every file in place before the manifest that lists it")
	for _, tok := range h.pms.tokens {
		assert.Equal(t, "tok", tok)
	}
}

func TestADashFileOutsideItsNamesFailsTheJob(t *testing.T) {
	for _, name := range []string{"../init-stream0.m4s", "media-00000.ts", "chunk-stream2-00001.m4s"} {
		h := setup(t, map[string]*worker{"video-0": {run: script(file(name, "x"), done("", ""))}})
		h.req.Args = shapeArgs(t, "dash-encode")
		s := &sink{}
		require.Error(t, h.relay.Execute(t.Context(), h.req, s), name)
		assert.Contains(t, s.stderr(), "video: worker-error: refusing file name", name)
	}
}

func TestAnHLSJobTakesNoDashOutput(t *testing.T) {
	h := setup(t, map[string]*worker{"video-0": {run: script(file("init-stream0.m4s", "x"), done("", ""))}})
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.Contains(t, s.stderr(), "video: worker-error")
}

func TestAPoolPodThatGoesSilentEndsItsJob(t *testing.T) {
	// A pool pod whose node loses power resets no connection: the relay's
	// pings end the job, rather than leave Plex's transcoder waiting.
	accepted := make(chan struct{})
	w := &worker{run: func(ctx context.Context, _ func(*videopb.Down) error) error {
		close(accepted)
		<-ctx.Done()
		return ctx.Err()
	}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second}))
	videopb.RegisterVideoServer(srv, w)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	p, err := netcut.New(l.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.Close() })

	h := setup(t, map[string]*worker{})
	h.relay.Workers = workers{{Name: "video-0", Addr: p.Addr()}}
	h.relay.Dial = func(_ context.Context, addr string) (videopb.VideoClient, io.Closer, error) {
		conn, err := grpc.NewClient(addr, relay.DialOptionsWith(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: time.Second})...)
		if err != nil {
			return nil, nil, err
		}
		return videopb.NewVideoClient(conn), conn, nil
	}
	s := &sink{}
	ran := make(chan error, 1)
	go func() { ran <- h.relay.Execute(t.Context(), h.req, s) }()
	<-accepted
	p.Cut()
	select {
	case err := <-ran:
		require.Error(t, err)
		assert.Contains(t, s.stderr(), "video: worker-error: ")
	case <-time.After(25 * time.Second):
		t.Fatal("the relay still waits on a pod that went silent")
	}
}

func TestALiveSessionsPlaylistIsFollowed(t *testing.T) {
	// Plex's Live TV session (finding I, livetv-dash): its playlist from the
	// first segment, the last listed still being written; the next read
	// names one more and ends. The worker gets the segments in order as one
	// MPEG-TS, and never the session's address or token. Plex serves a live
	// session only to its own transcoder, from loopback inside its network
	// namespace: from the manager's address it is "direct play", which a
	// session that converts refuses with 404 (talos, revs 111 and 112), so
	// the relay reads it through Live, as the capture's trace shows the
	// transcoder does.
	segs := map[string]string{"00007.ts": "G seven ", "00008.ts": "G eight ", "00009.ts": "G nine"}
	var reads atomic.Int32
	plex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.UserAgent(), "Lavf/") || r.Header.Get("Range") != "bytes=0-" || r.Header.Get("X-Plex-Token") != "" {
			http.NotFound(w, r) // "Session ... doesn't allow direct play"
			return
		}
		name := path.Base(r.URL.Path)
		if name == "index.m3u8" {
			pl := "#EXTM3U\n#EXT-X-VERSION:4\n#EXT-X-TARGETDURATION:3\n#EXT-X-MEDIA-SEQUENCE:7\n" +
				"#EXTINF:0.967633, nodesc\n00007.ts?X-Plex-Incomplete-Segments=1\n" +
				"#EXTINF:0.066733, nodesc\n00008.ts?X-Plex-Incomplete-Segments=1\n"
			if reads.Add(1) > 1 {
				pl += "#EXTINF:1.001000, nodesc\n00009.ts?X-Plex-Incomplete-Segments=1\n#EXT-X-ENDLIST\n"
			}
			_, _ = io.WriteString(w, pl)
			return
		}
		b, ok := segs[name]
		if !ok || r.URL.Query().Get("X-Plex-Incomplete-Segments") != "1" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, b)
	}))
	t.Cleanup(plex.Close)
	w := &worker{eof: make(chan struct{})}
	w.run = func(ctx context.Context, send func(*videopb.Down) error) error {
		select {
		case <-w.eof:
		case <-ctx.Done():
			return ctx.Err()
		}
		return send(done("", ""))
	}
	h := setup(t, map[string]*worker{"video-0": w})
	h.relay.Live = plexsession.PMS{Addr: plex.URL, HTTP: plex.Client()}
	h.relay.LivePoll = time.Millisecond
	h.req.Args = argsOf(t, "livetv-dash")
	s := &sink{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, h.relay.Execute(ctx, h.req, s), s.stderr())
	w.mu.Lock()
	defer w.mu.Unlock()
	assert.Equal(t, "G seven G eight G nine", w.input.String())
	assert.NotContains(t, string(w.job), "livetv/sessions", "the worker never sees where its input comes from")
	assert.NotContains(t, string(w.job), "REDACTED")
}

func TestAProgressAnswerPlexHoldsStallsNothing(t *testing.T) {
	// Plex answers a live DASH session's progress only once its first
	// manifest is in (talos, rev 114: each browser tune's first report hung
	// until Plex cancelled the job 15-20 s later, the relay waiting on it,
	// its files and manifest queued behind). Plex's transcoder reports from
	// a thread of its own; the relay carries on and posts the manifest.
	h := setup(t, map[string]*worker{"video-0": {run: script(
		&videopb.Down{Kind: &videopb.Down_Progress{Progress: &videopb.Progress{Query: "progress=0.0&size=-1&remaining=0&speed=0.0&vdec_hw_status=1"}}},
		file("init-stream0.m4s", "i0"), file("init-stream1.m4s", "i1"),
		file("chunk-stream0-00001.m4s", "v1"), file("chunk-stream1-00001.m4s", "a1"),
		manifest("<MPD>1</MPD>"), done("", ""),
	)}})
	h.req.Args = shapeArgs(t, "dash-encode")
	h.pms.holdProgress.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := &sink{}
	require.NoError(t, h.relay.Execute(ctx, h.req, s), s.stderr())
	_, lists := h.pms.snapshot()
	assert.Equal(t, []string{"<MPD>1</MPD>"}, lists)
}

func TestAPeriodicReportReplacesNoOther(t *testing.T) {
	// While Plex holds a report, a newer progress report replaces one still
	// waiting, but never the input's duration, which Plex waits for before
	// it starts a live session.
	report := func(q string) *videopb.Down {
		return &videopb.Down{Kind: &videopb.Down_Progress{Progress: &videopb.Progress{Query: q}}}
	}
	var h *harness
	reported := func() bool {
		calls, _ := h.pms.snapshot()
		return slices.ContainsFunc(calls, func(c string) bool { return strings.HasSuffix(c, "/progress?duration=-1.000000") })
	}
	run := script(
		report("progress=-1.0&size=-1&remaining=-1&speed=0.0&vdec_hw_status=1"),
		report("duration=-1.000000"),
		report("progress=-1.0&size=-1&remaining=-1&speed=1.0&vdec_hw_status=1"),
		file("init-stream0.m4s", "i0"), file("init-stream1.m4s", "i1"),
		file("chunk-stream0-00001.m4s", "v1"), file("chunk-stream1-00001.m4s", "a1"),
		manifest("<MPD>1</MPD>"),
	)
	h = setup(t, map[string]*worker{"video-0": {run: func(ctx context.Context, send func(*videopb.Down) error) error {
		if err := run(ctx, send); err != nil {
			return err
		}
		// The job runs on, as a live one does, until Plex has the duration.
		for end := time.Now().Add(5 * time.Second); !reported() && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
		return send(done("", ""))
	}}})
	h.req.Args = shapeArgs(t, "dash-encode")
	h.pms.holdProgress.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, h.relay.Execute(ctx, h.req, &sink{}))
	assert.True(t, reported(), "the duration reached Plex")
}

// A running conversion's placement is its pod and node, and the encoder and
// decoder the worker reports, by Plex's transcode session; it is gone once
// the conversion ends. Plex reports the session as its own software
// transcode, and the activity monitor labels it with this instead.
func TestARunningConversionIsPlacedOnItsWorker(t *testing.T) {
	job, err := video.Parse(libraryArgs(t), map[string]string{"X_PLEX_TOKEN": "tok"})
	require.NoError(t, err)
	placements := &relay.Placements{}
	var during relay.Placement
	var placed bool
	h := setup(t, map[string]*worker{"video-0": {run: func(ctx context.Context, send func(*videopb.Down) error) error {
		started := &videopb.Down{Kind: &videopb.Down_Started{Started: &videopb.Started{Encoder: "h264_qsv", Decoder: "vaapi"}}}
		if err := send(started); err != nil {
			return err
		}
		if err := send(seg(0, 0, 8.008, false)); err != nil {
			return err
		}
		for range 200 {
			if during, placed = placements.Get(job.Session); placed && during.Encoder != "" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		return send(done("", ""))
	}}})
	h.relay.Placements = placements
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s))
	require.EqualValues(t, 0, s.exit(), s.stderr())

	require.True(t, placed, "placed while it ran")
	assert.Equal(t, relay.Placement{Worker: "video-0", Node: "node-of-video-0", Pool: relay.PoolGPU, Encoder: "h264_qsv", Decoder: "vaapi"}, during)
	_, still := placements.Get(job.Session)
	assert.False(t, still, "gone once it ended")
}

// The CPU pool (docs/superpowers/specs/2026-11-10-cpu-video-route-design.md):
// ordered per conversion, each pool the other's second chance, a pod's
// FailedPrecondition before any output passing it over, only a GPU
// placement counted in the Lease.

func TestAConversionGoesToTheCPUPoolFirstWhenClustarrIsBusy(t *testing.T) {
	gpu, cpu := &worker{run: script(seg(0, 0, 8, false), done("", ""))}, &worker{run: script(seg(0, 0, 8, false), done("", ""))}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": cpu}, true)
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	assert.NotEmpty(t, cpu.job)
	assert.Empty(t, gpu.job)
	assert.Zero(t, h.count.begun, "a CPU conversion is not in the GPU Lease")
	routed, passed := h.seen()
	assert.Equal(t, []string{relay.PoolCPU}, routed)
	assert.Empty(t, passed)
}

func TestAConversionGoesToTheGPUPoolWhenClustarrIsIdle(t *testing.T) {
	gpu, cpu := &worker{run: script(seg(0, 0, 8, false), done("", ""))}, &worker{run: script(seg(0, 0, 8, false), done("", ""))}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": cpu}, false)
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	assert.NotEmpty(t, gpu.job)
	assert.Empty(t, cpu.job)
	assert.Equal(t, 1, h.count.begun)
	assert.Equal(t, 1, h.count.done)
	routed, passed := h.seen()
	assert.Equal(t, []string{relay.PoolGPU}, routed)
	assert.Empty(t, passed)
}

func TestAFullGPUPoolFallsBackToTheCPUPool(t *testing.T) {
	cpu := &worker{run: script(seg(0, 0, 8, false), done("", ""))}
	h := setup2(t, map[string]*worker{"video-0": {refuse: codes.ResourceExhausted}}, map[string]*worker{"cpu-0": cpu}, false)
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	assert.NotEmpty(t, cpu.job)
	assert.Zero(t, h.count.begun)
	routed, passed := h.seen()
	assert.Equal(t, []string{relay.PoolCPU}, routed)
	assert.Equal(t, []string{"gpu:full"}, passed)
}

func TestAFullCPUPoolFallsBackToTheGPUPool(t *testing.T) {
	gpu := &worker{run: script(seg(0, 0, 8, false), done("", ""))}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": {refuse: codes.ResourceExhausted}}, true)
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	assert.NotEmpty(t, gpu.job)
	assert.Equal(t, 1, h.count.begun)
	routed, passed := h.seen()
	assert.Equal(t, []string{relay.PoolGPU}, routed)
	assert.Equal(t, []string{"cpu:full"}, passed)
}

func TestASourceTheCPUPoolPassesOverRunsOnTheGPU(t *testing.T) {
	cpu := &worker{run: failing(codes.FailedPrecondition, "not for this pool: hevc")}
	gpu := &worker{}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": cpu}, true)
	var placed relay.Placement
	var ok bool
	gpu.run = func(_ context.Context, send func(*videopb.Down) error) error {
		// While it runs: the relay places the conversion right after the
		// accept, on its own goroutine, so wait for it rather than race it.
		for range 1000 {
			if placed, ok = h.relay.Placements.Get(sessionOf(t, h)); ok {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if err := send(seg(0, 0, 8, false)); err != nil {
			return err
		}
		return send(done("", ""))
	}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	assert.NotEmpty(t, cpu.job, "the CPU pool was asked")
	assert.NotEmpty(t, gpu.job, "and the GPU pool ran it")
	assert.True(t, ok, "placed while running")
	assert.Equal(t, relay.PoolGPU, placed.Pool)
	assert.Equal(t, "video-0", placed.Worker)
	assert.Equal(t, 1, h.count.begun)
	assert.Equal(t, 1, h.count.done)
	routed, passed := h.seen()
	assert.Equal(t, []string{relay.PoolGPU}, routed, "a pool passed over took nothing")
	assert.Equal(t, []string{"cpu:ineligible"}, passed)
	assert.Empty(t, h.refs, "no refusal")
	_, ok = h.relay.Placements.Get(sessionOf(t, h))
	assert.False(t, ok, "removed at the end")
}

func TestAWorkerThatDiesAfterAcceptingIsNotPassedOver(t *testing.T) {
	cpu := &worker{run: failing(codes.Aborted, "the pod is wedged")}
	gpu := &worker{run: script(seg(0, 0, 8, false), done("", ""))}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": cpu}, true)
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.Contains(t, s.stderr(), "video: worker-error: ")
	assert.Empty(t, gpu.job, "only FailedPrecondition is a pass-over")
	assert.Equal(t, []video.Reason{video.ReasonWorkerError}, h.refs)
	_, passed := h.seen()
	assert.Empty(t, passed)
}

func TestAJobNoPoolTakesIsRefusedOnce(t *testing.T) {
	cpu := &worker{run: failing(codes.FailedPrecondition, "not for this pool: hevc")}
	h := setup2(t, map[string]*worker{"video-0": {refuse: codes.ResourceExhausted}}, map[string]*worker{"cpu-0": cpu}, true)
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.EqualValues(t, 1, s.exit())
	assert.Contains(t, s.stderr(), "video: full: ")
	assert.Equal(t, []video.Reason{video.ReasonFull}, h.refs, "refused once, full since a pod was full")
	assert.Zero(t, h.count.begun)
	_, passed := h.seen()
	assert.Equal(t, []string{"cpu:ineligible", "gpu:full"}, passed)

	// With no GPU pod ready either, the refusal is no-pool.
	cpu = &worker{run: failing(codes.FailedPrecondition, "not for this pool: hevc")}
	h = setup2(t, map[string]*worker{}, map[string]*worker{"cpu-0": cpu}, true)
	s = &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.Contains(t, s.stderr(), "video: no-pool: ")
	assert.Equal(t, []video.Reason{video.ReasonNoPool}, h.refs)
}

func TestAStreamedInputIsPumpedAgainForTheSecondPool(t *testing.T) {
	// A Live TV input the CPU pool read a chunk of before it passed the job
	// over is streamed to the GPU pool from its first byte again, never
	// resumed where the CPU pool left it.
	live := bytes.Repeat([]byte("TS packet bytes."), 64<<10) // 1 MiB
	cpu := &worker{}
	cpu.run = func(ctx context.Context, _ func(*videopb.Down) error) error {
		for {
			cpu.mu.Lock()
			n := cpu.input.Len()
			cpu.mu.Unlock()
			if n >= 256<<10 {
				return status.Error(codes.FailedPrecondition, "not for this pool: hevc")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	gpu := &worker{eof: make(chan struct{})}
	gpu.run = func(ctx context.Context, send func(*videopb.Down) error) error {
		select {
		case <-gpu.eof:
		case <-ctx.Done():
			return ctx.Err()
		}
		return send(done("", ""))
	}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": cpu}, true)
	h.pms.serve["/livetv/sessions/abc/index.ts"] = live
	for i, a := range h.req.Args {
		if a == "-i" {
			h.req.Args[i+1] = "http://127.0.0.1:32400/livetv/sessions/abc/index.ts"
		}
	}
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s), s.stderr())
	cpu.mu.Lock()
	cpuGot := bytes.Clone(cpu.input.Bytes())
	cpu.mu.Unlock()
	gpu.mu.Lock()
	gpuGot := bytes.Clone(gpu.input.Bytes())
	gpu.mu.Unlock()
	require.GreaterOrEqual(t, len(cpuGot), 256<<10, "the CPU pool read a chunk before it passed")
	assert.True(t, bytes.HasPrefix(live, cpuGot), "the CPU pool read the input from its start")
	assert.True(t, bytes.Equal(live, gpuGot), "the GPU pool got %d of %d bytes, from the start", len(gpuGot), len(live))
	_, passed := h.seen()
	assert.Equal(t, []string{"cpu:ineligible"}, passed)
}

func TestARestartIsPlacedAfresh(t *testing.T) {
	// A seek restarts the job: it is routed afresh and may land on the
	// other pool, its placement replaced, never doubled.
	gpu, cpu := &worker{run: script(seg(0, 0, 8, false), done("", ""))}, &worker{run: script(seg(0, 0, 8, false), done("", ""))}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": cpu}, true)
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	h.cpuFirst = false
	require.NoError(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	_, ok := h.relay.Placements.Get(sessionOf(t, h))
	assert.False(t, ok, "no placement outlives its run")
	routed, _ := h.seen()
	assert.Equal(t, []string{relay.PoolCPU, relay.PoolGPU}, routed)
	assert.NotEmpty(t, cpu.job)
	assert.NotEmpty(t, gpu.job)
	assert.Equal(t, 1, h.count.begun, "only the GPU run was counted")
}

func TestAnUnreachableFirstPoolIsPassedOver(t *testing.T) {
	// Every pod of the first pool refuses with something other than full or
	// shape (a rollout's terminating pod, a crashed one answering
	// Unavailable): the spec's "then the second pool's" -- the GPU pool
	// takes the tune, and no refusal is counted. With both pools so, the
	// job is refused worker-error with the last pool's error.
	gpu := &worker{run: script(seg(0, 0, 8, false), done("", ""))}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": {refuse: codes.Unavailable}}, true)
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s), s.stderr())
	assert.NotEmpty(t, gpu.job, "the GPU pool took it")
	assert.Empty(t, h.refs, "no refusal")
	routed, passed := h.seen()
	assert.Equal(t, []string{relay.PoolGPU}, routed)
	assert.Empty(t, passed, "an unreachable pool is not a full or ineligible one")

	h = setup2(t, map[string]*worker{"video-0": {refuse: codes.Unavailable}}, map[string]*worker{"cpu-0": {refuse: codes.Unavailable}}, true)
	s = &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.Contains(t, s.stderr(), "video: worker-error: video-0: ", "the last pool's error")
	assert.Equal(t, []video.Reason{video.ReasonWorkerError}, h.refs)
}

func TestAPassedOverPoolsPumpEndsWithIt(t *testing.T) {
	// The first pool's pump reads Plex's Live TV session only while its
	// conversion lives: once the pool is passed over, the pump ends with
	// the conversion's context and logs no failure, so the pass-over of a
	// Live TV tune reads as what it is.
	live := bytes.Repeat([]byte("TS packet bytes."), 64<<10) // 1 MiB
	cpu := &worker{}
	cpu.run = func(ctx context.Context, _ func(*videopb.Down) error) error {
		for {
			cpu.mu.Lock()
			n := cpu.input.Len()
			cpu.mu.Unlock()
			if n >= 256<<10 {
				return status.Error(codes.FailedPrecondition, "not for this pool: hevc")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	gpu := &worker{eof: make(chan struct{})}
	gpu.run = func(ctx context.Context, send func(*videopb.Down) error) error {
		select {
		case <-gpu.eof:
		case <-ctx.Done():
			return ctx.Err()
		}
		return send(done("", ""))
	}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": cpu}, true)
	var logged lockedBuffer
	h.relay.Logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	h.pms.slow = map[string][]byte{"/livetv/sessions/abc/index.ts": live}
	for i, a := range h.req.Args {
		if a == "-i" {
			h.req.Args[i+1] = "http://127.0.0.1:32400/livetv/sessions/abc/index.ts"
		}
	}
	s := &sink{}
	require.NoError(t, h.relay.Execute(t.Context(), h.req, s), s.stderr())
	time.Sleep(50 * time.Millisecond) // the first pump's last read, if it were still running
	assert.NotContains(t, logged.String(), "stream an input to the pool", "the passed-over pool's pump logged a failure")
	assert.NotContains(t, logged.String(), "level=WARN")
}

// lockedBuffer is a bytes.Buffer a logger may write while the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestAnOverlappingRestartKeepsTheNewPlacement(t *testing.T) {
	// PMS starts a seek's new transcoder before the old one has let go, so
	// two runs of one session overlap, now possibly on different pools; the
	// old run's end must not remove the placement the new run set.
	release, oldStarted := make(chan struct{}), make(chan struct{})
	var once sync.Once
	cpu := &worker{run: func(ctx context.Context, send func(*videopb.Down) error) error {
		if err := send(seg(0, 0, 8, false)); err != nil {
			return err
		}
		once.Do(func() { close(oldStarted) })
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return send(done("", ""))
	}}
	gpuStarted, gpuRelease := make(chan struct{}), make(chan struct{})
	gpu := &worker{run: func(ctx context.Context, send func(*videopb.Down) error) error {
		if err := send(seg(0, 0, 8, false)); err != nil {
			return err
		}
		close(gpuStarted)
		select {
		case <-gpuRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
		return send(done("", ""))
	}}
	h := setup2(t, map[string]*worker{"video-0": gpu}, map[string]*worker{"cpu-0": cpu}, true)
	session := sessionOf(t, h)
	oldDone := make(chan error, 1)
	go func() { oldDone <- h.relay.Execute(t.Context(), h.req, &sink{}) }()
	<-oldStarted
	placed := func(pool string) bool { p, ok := h.relay.Placements.Get(session); return ok && p.Pool == pool }
	require.Eventually(t, func() bool { return placed(relay.PoolCPU) }, 5*time.Second, time.Millisecond)

	h.cpuFirst = false // the restart lands on the GPU pool
	newDone := make(chan error, 1)
	go func() { newDone <- h.relay.Execute(t.Context(), h.req, &sink{}) }()
	<-gpuStarted
	require.Eventually(t, func() bool { return placed(relay.PoolGPU) }, 5*time.Second, time.Millisecond, "the new run's placement replaced the old")

	close(release) // the old run ends while the new one runs
	require.NoError(t, <-oldDone)
	assert.True(t, placed(relay.PoolGPU), "the old run's end removed the new run's placement")

	close(gpuRelease)
	require.NoError(t, <-newDone)
	_, ok := h.relay.Placements.Get(session)
	assert.False(t, ok, "removed when its own run ends")
}

func TestAShapeRefusalLogsPlexsFilters(t *testing.T) {
	// talos, 2026-12-16: "video filter yadif" was logged with no argv, so
	// the chain Plex wrote could not be read back.
	h := setup(t, map[string]*worker{"video-0": {run: script(done("", ""))}})
	for i, a := range h.req.Args {
		if a == "-filter_complex" {
			h.req.Args[i+1] = strings.Replace(h.req.Args[i+1], "[0:0]scale", "[0:0]drawtext=text=x,scale", 1)
		}
	}
	var logs bytes.Buffer
	h.relay.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	s := &sink{}
	require.Error(t, h.relay.Execute(t.Context(), h.req, s))
	assert.Contains(t, s.stderr(), "video: shape: ")
	assert.Contains(t, logs.String(), `"filter_complex":"[0:0]drawtext=text=x,scale=w=720:h=404`)
}

func TestAShapeRefusalLogsEveryFilterChain(t *testing.T) {
	// talos, 2026-12-16: Boost Voices on a Live TV channel was refused
	// "-q:1" and the log showed the video's chain alone; the audio's
	// speechnorm was in a second -filter_complex.
	h := setup(t, map[string]*worker{"video-0": {run: script(done("", ""))}})
	h.req.Args = append([]string{"-filter_complex", "[0:1] speechnorm[9]", "-q:9", "0"}, h.req.Args...)
	var logs bytes.Buffer
	h.relay.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	require.Error(t, h.relay.Execute(t.Context(), h.req, &sink{}))
	assert.Contains(t, logs.String(), `"filter_complex":"[0:1] speechnorm[9];[0:0]`)
}
