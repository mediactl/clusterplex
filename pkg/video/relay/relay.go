// Package relay is the manager's side of the GPU pool: it hands a video
// conversion to a pool pod with a free slot, streams the pod the inputs
// Plex serves, writes each segment the pod streams back into Plex's
// session directory, and only then tells Plex about it. A conversion the
// pool cannot take is refused with its reason: none ever runs on Plex's
// node. It links no ffgo.
package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/mediactl/clusterplex/pkg/hashring"
	"github.com/mediactl/clusterplex/pkg/plexsession"
	"github.com/mediactl/clusterplex/pkg/remoteexec"
	"github.com/mediactl/clusterplex/pkg/video"
	pb "github.com/mediactl/clusterplex/proto"
	"github.com/mediactl/clusterplex/proto/videopb"
)

// errNoLogger is what a type nobody handed a Logger answers where its work
// starts (the 2026-11-10 structured-logging design §5): it invents none.
var errNoLogger = errors.New("relay: Logger is required")

// hlsName is the only segment name a worker may write for an HLS job:
// Plex's pattern; dashName a DASH job's, the remux pool's names.
var (
	hlsName  = regexp.MustCompile(`^media-\d{5,}\.ts$`)
	dashName = regexp.MustCompile(`^(init-stream[01]|chunk-stream[01]-\d{5,})\.m4s$`)
)

// inputChunk is how much of a streamed input one Chunk carries.
const inputChunk = 256 << 10

// Relay routes Plex's video conversions to the pools.
type Relay struct {
	// Workers are the GPU pool's ready pods.
	Workers remoteexec.WorkerLister
	// CPU is the CPU pool's ready pods (PoolCPU); nil: no CPU pool.
	CPU remoteexec.WorkerLister
	// CPUFirst says, per conversion, whether the CPU pool is asked before
	// the GPU pool (clustarr holds intel work, or the route is always CPU);
	// nil: never first, the CPU pool is only the GPU pool's second chance.
	CPUFirst func(ctx context.Context) bool
	// Routed is told the pool that took each conversion (its pod's first
	// message arrived); PassedOver each pool passed over for one, with the
	// reason: "full" (every ready pod's slots taken) or "ineligible" (the
	// pod judged the source beyond its rule). A pool with no ready pod, or
	// none that could be reached, is passed over untold. nil tells nothing.
	Routed     func(pool string)
	PassedOver func(pool, reason string)
	Dial       func(ctx context.Context, addr string) (videopb.VideoClient, io.Closer, error)
	PMS        plexsession.PMS
	// Live is Plex as its own transcoder reaches it: on loopback inside
	// Plex's network namespace, the only requests Plex serves a Live TV
	// session to; from PMS's address it is direct play, which a session
	// that converts refuses. Zero is PMS.
	Live plexsession.PMS
	// Count publishes how many conversions run (pkg/video/lease); nil
	// publishes nothing.
	Count interface{ Begin(context.Context) func() }
	// Refused is told each refusal's reason; Startup each job's start-up
	// overhead: its first segment's arrival less the input time it covers.
	Refused func(video.Reason)
	Startup func(time.Duration)
	// Placements, when set, records where each running conversion is
	// (Placement), for the activity monitor.
	Placements *Placements
	Logger     *slog.Logger
	// Now is the clock. Default time.Now.
	Now func() time.Time
	// ThrottlePoll is how often a held conversion asks Plex whether it may
	// go on, as Plex's transcoder PUTs progress in sloth mode. Default
	// DefaultThrottlePoll.
	ThrottlePoll time.Duration
	// LivePoll is how long a Live TV input waits for its playlist to name a
	// new segment. Default DefaultLivePoll.
	LivePoll time.Duration
}

// DefaultThrottlePoll is Plex's own sloth-mode cadence (finding P).
const DefaultThrottlePoll = 500 * time.Millisecond

func (r *Relay) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// refusal is a conversion ended with a reason other than success.
type refusal struct {
	reason video.Reason
	err    error
	// filters is a shape refusal's -filter_complex, logged so a filter the
	// parser does not know arrives with the chain Plex wrote (talos,
	// 2026-12-16: "video filter yadif" came with no argv to read).
	filters string
}

func (e *refusal) Error() string { return string(e.reason) + ": " + e.err.Error() }
func (e *refusal) Unwrap() error { return e.err }

func refuse(reason video.Reason, err error) error { return &refusal{reason: reason, err: err} }

// finish tells the shim how the job ended: exit 0, or 1 with
// "video: <reason>: <detail>" on stderr.
func (r *Relay) finish(sink remoteexec.Sink, job video.Job, err error) error {
	if err == nil {
		return remoteexec.Finish(sink, "video", nil)
	}
	var rf *refusal
	if !errors.As(err, &rf) {
		rf = &refusal{reason: video.ReasonWorkerError, err: err}
	}
	if r.Refused != nil {
		r.Refused(rf.reason)
	}
	if rf.reason == video.ReasonCancelled {
		// Plex ended the job, as it ends every session: no warning.
		r.Logger.Info("video conversion ended by Plex", "reason", rf.reason, "session", job.Session)
	} else {
		attrs := []any{"reason", rf.reason, "session", job.Session, "err", rf.err}
		if rf.filters != "" {
			attrs = append(attrs, "filter_complex", rf.filters)
		}
		r.Logger.Warn("video conversion refused", attrs...)
	}
	return remoteexec.Finish(sink, "video", rf)
}

// Execute runs one conversion, start to end, and always answers the shim.
func (r *Relay) Execute(ctx context.Context, req *pb.ExecRequest, sink remoteexec.Sink) error {
	if r.Logger == nil {
		return errNoLogger
	}
	began := r.now()
	job, err := video.Parse(req.GetArgs(), req.GetEnv())
	if err != nil {
		rf := &refusal{reason: video.ReasonShape, err: err}
		// Every chain: Plex writes the audio's in a -filter_complex of its
		// own after the video's.
		var chains []string
		for i, a := range req.GetArgs() {
			if a == "-filter_complex" && i+1 < len(req.GetArgs()) {
				chains = append(chains, req.GetArgs()[i+1])
			}
		}
		rf.filters = strings.Join(chains, ";")
		return r.finish(sink, job, rf)
	}
	return r.finish(sink, job, r.run(ctx, req.GetCwd(), job, began))
}

// errNotForPool is a pod's FailedPrecondition before any output: the pod
// judged the source beyond its rule (video.ErrNotForPool), so the pool is
// passed over and the next asked.
var errNotForPool = errors.New("not for this pool")

// run tries the job on each pool in order (order): a pool with no ready pod,
// none that could be reached or opened, or every ready pod full is passed
// over, as is one whose pod judged the source beyond its rule; a pod that
// cannot run the shape, or one that fails once it has accepted, refuses for
// all. A job no pool took is refused full when any pod was full, else with
// the last pool's reason (no-pool, or the worker-error of its pods).
func (r *Relay) run(ctx context.Context, cwd string, job video.Job, began time.Time) error {
	full := false
	var last error
	for _, p := range r.order(ctx, job) {
		ws, err := p.workers.ListReady(ctx)
		if err != nil {
			last = refuse(video.ReasonNoPool, fmt.Errorf("list the %s pool: %w", p.name, err))
			continue
		}
		if len(ws) == 0 {
			last = refuse(video.ReasonNoPool, fmt.Errorf("no ready %s video transcode pod", p.name))
			continue
		}
		c, err := r.open(ctx, ws, job)
		if err != nil {
			var rf *refusal
			switch {
			case errors.As(err, &rf) && rf.reason == video.ReasonFull:
				full = true
				r.passedOver(p.name, "full", job)
				continue
			case errors.As(err, &rf) && rf.reason == video.ReasonWorkerError:
				// No pod of the pool could be reached or opened (a rollout's
				// terminating pod, a crashed one): the next pool's chance.
				r.Logger.Warn("video pool unreachable; trying the next", "pool", p.name, "session", job.Session, "err", rf.err)
				last = err
				continue
			}
			return err
		}
		c.pool = p.name
		err = r.serve(ctx, cwd, job, c, began)
		if errors.Is(err, errNotForPool) {
			r.passedOver(p.name, "ineligible", job)
			continue
		}
		return err
	}
	if full {
		return refuse(video.ReasonFull, errors.New("every ready pod's slots are taken"))
	}
	if last != nil {
		return last
	}
	return refuse(video.ReasonNoPool, errors.New("no pool takes this conversion"))
}

func (r *Relay) passedOver(pool, reason string, job video.Job) {
	r.Logger.Info("video pool passed over", "pool", pool, "reason", reason, "session", job.Session)
	if r.PassedOver != nil {
		r.PassedOver(pool, reason)
	}
}

// serve runs the accepted conversion on its pool to its end: placed,
// counted in the Lease while it is the GPU pool's, its inputs pumped, its
// output relayed. errNotForPool is the pod passing the job over before
// any output, with the placement and the count already undone.
func (r *Relay) serve(ctx context.Context, cwd string, job video.Job, c *conversion, began time.Time) error {
	defer c.close()
	if r.Count != nil && c.pool == PoolGPU {
		defer r.Count.Begin(ctx)()
	}
	placed := r.Placements.set(job.Session, Placement{Worker: c.worker, Node: c.node, Pool: c.pool})
	defer r.Placements.remove(job.Session, placed)
	log := r.Logger.With("worker", c.worker, "pool", c.pool, "session", job.Session)
	log.Info("video conversion started", "output", job.Output, "width", job.Video.Width, "height", job.Video.Height)
	// The pump lives as long as the conversion, not the job: once this pool
	// is passed over, its reads of Plex's session end with the stream.
	go c.pump(c.ctx, r, job)
	err := r.relay(ctx, cwd, job, c, newLister(r.PMS, job), began)
	if ctx.Err() != nil {
		return refuse(video.ReasonCancelled, ctx.Err())
	}
	return err
}

// conversion is one accepted job's stream to its worker.
type conversion struct {
	worker string
	node   string
	pool   string
	stream videopb.Video_ConvertClient
	ctx    context.Context // the stream's, ended by close
	cancel context.CancelFunc
	closer io.Closer
	sendMu sync.Mutex
}

func (c *conversion) close() {
	c.cancel()
	_ = c.closer.Close()
}

func (c *conversion) send(up *videopb.Up) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return c.stream.Send(up)
}

// order is the pool's pods to try: the one the hash ring names for the
// job first (a tie-break, so a file returns where it ran), then the rest.
func order(ws []remoteexec.Worker, key string) []remoteexec.Worker {
	names := make([]string, len(ws))
	for i, w := range ws {
		names[i] = w.Name
	}
	pick := hashring.New(names...).Locate(key)
	out := slices.Clone(ws)
	slices.SortStableFunc(out, func(a, b remoteexec.Worker) int {
		switch {
		case a.Name == pick:
			return -1
		case b.Name == pick:
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// open hands the job to the first pod that accepts it. A full pod is
// passed over; a pod that cannot run the shape refuses for all of them.
func (r *Relay) open(ctx context.Context, ws []remoteexec.Worker, job video.Job) (*conversion, error) {
	last := refuse(video.ReasonWorkerError, errors.New("no pod could be reached"))
	full := false
	for _, w := range order(ws, job.RingKey()) {
		client, closer, err := r.Dial(ctx, w.Addr)
		if err != nil {
			r.Logger.Warn("dial a video transcode pod", "worker", w.Name, "err", err)
			last = refuse(video.ReasonWorkerError, fmt.Errorf("dial %s: %w", w.Name, err))
			continue
		}
		cctx, cancel := context.WithCancel(ctx)
		c := &conversion{worker: w.Name, node: w.Node, ctx: cctx, cancel: cancel, closer: closer}
		c.stream, err = client.Convert(cctx)
		if err == nil {
			err = c.send(&videopb.Up{Kind: &videopb.Up_Job{Job: job.Proto()}})
		}
		if err == nil {
			md, herr := c.stream.Header()
			if herr == nil && len(md.Get(video.AcceptedHeader)) > 0 {
				return c, nil
			}
			if _, err = c.stream.Recv(); err == nil {
				err = errors.New("output before the job was accepted")
			}
		}
		c.close()
		switch {
		case ctx.Err() != nil:
			return nil, refuse(video.ReasonCancelled, ctx.Err())
		case status.Code(err) == codes.ResourceExhausted:
			full = true
		case status.Code(err) == codes.InvalidArgument:
			return nil, refuse(video.ReasonShape, fmt.Errorf("%s: %s", w.Name, status.Convert(err).Message()))
		default:
			last = refuse(video.ReasonWorkerError, fmt.Errorf("%s: %w", w.Name, err))
		}
	}
	if full {
		return nil, refuse(video.ReasonFull, fmt.Errorf("every ready pod's slots are taken (%d pods)", len(ws)))
	}
	return nil, last
}

// pump streams every input the worker cannot read itself, each from the
// start, and ends the job's input side when all are sent. A failed read is
// sent as the input's error, which fails the job on the worker.
func (c *conversion) pump(ctx context.Context, r *Relay, job video.Job) {
	var wg sync.WaitGroup
	for i, in := range job.Inputs {
		if !in.Streamed {
			continue
		}
		wg.Go(func() {
			if err := c.stream1(ctx, r, job, int32(i), in); err != nil && ctx.Err() == nil {
				r.Logger.Warn("stream an input to the pool", "session", job.Session, "input", i, "err", err)
				_ = c.send(&videopb.Up{Kind: &videopb.Up_Input{Input: &videopb.Chunk{Input: int32(i), Error: err.Error()}}})
			}
		})
	}
	wg.Wait()
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	_ = c.stream.CloseSend()
}

func (c *conversion) stream1(ctx context.Context, r *Relay, job video.Job, i int32, in video.Input) error {
	if in.Live {
		return c.followLive(ctx, r, job, i, in)
	}
	var (
		rc  io.ReadCloser
		err error
	)
	if u, perr := url.Parse(in.Source); perr == nil && (u.Scheme == "http" || u.Scheme == "https") {
		rc, err = r.PMS.Open(ctx, in.Source, job.Token)
	} else {
		rc, err = os.Open(in.Source)
	}
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = rc.Close() })
	defer stop()
	defer func() { _ = rc.Close() }()
	buf := make([]byte, inputChunk)
	for {
		n, err := rc.Read(buf)
		if n > 0 {
			if serr := c.send(&videopb.Up{Kind: &videopb.Up_Input{Input: &videopb.Chunk{Input: i, Data: slices.Clone(buf[:n])}}}); serr != nil {
				return serr
			}
		}
		if errors.Is(err, io.EOF) {
			return c.send(&videopb.Up{Kind: &videopb.Up_Input{Input: &videopb.Chunk{Input: i, Eof: true}}})
		}
		if err != nil {
			return err
		}
	}
}

// relay applies the worker's output until its Done.
func (r *Relay) relay(ctx context.Context, cwd string, job video.Job, c *conversion, list *lister, began time.Time) error {
	first := true
	// What the log tells of a job: its first output, its first manifest or
	// list line, the first progress report that failed.
	output, posted := false, false
	wall := time.Now() // the log's clock, apart from r.Now's
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	rep := newReporter(rctx, r, job)
	// hold is sloth mode for a throttle answer the reporter got: the relay
	// reads nothing more from the worker meanwhile, whose bounded windows
	// then stop its pipeline (finding P).
	hold := func() error {
		query, ok := rep.held()
		if !ok {
			return nil
		}
		held := time.Now()
		r.Logger.Info("Plex throttles the conversion", "session", job.Session, "after", held.Sub(wall), "progress", query)
		if err := r.sloth(ctx, job, query); err != nil {
			return refuse(video.ReasonCancelled, err)
		}
		r.Logger.Info("Plex released the conversion", "session", job.Session, "held", time.Since(held))
		return nil
	}
	// routed is whether the pod took the job: its first message of any kind
	// arrived. A FailedPrecondition before that is the pod passing the job
	// over (video.ErrNotForPool); after it, a worker error like any other.
	routed := false
	for {
		down, err := c.stream.Recv()
		if err != nil {
			if status.Code(err) == codes.FailedPrecondition && !routed {
				return fmt.Errorf("%w: %s", errNotForPool, status.Convert(err).Message())
			}
			if errors.Is(err, io.EOF) {
				err = errors.New("the worker ended the stream without Done")
			}
			return refuse(video.ReasonWorkerError, err)
		}
		if !routed {
			routed = true
			if r.Routed != nil {
				r.Routed(c.pool)
			}
		}
		if err := hold(); err != nil {
			return err
		}
		dash := job.Output == video.OutputDASH
		switch k := down.GetKind().(type) {
		case *videopb.Down_File:
			if !output {
				output = true
				r.Logger.Info("first output from the pool", "session", job.Session, "after", time.Since(wall))
			}
			if !dash {
				return refuse(video.ReasonWorkerError, errors.New("a file for an HLS job"))
			}
			if err := plexsession.WriteFile(cwd, k.File.GetName(), k.File.GetData(), dashName); err != nil {
				return refuse(video.ReasonWorkerError, err)
			}
		case *videopb.Down_Manifest:
			if !dash {
				return refuse(video.ReasonWorkerError, errors.New("a manifest for an HLS job"))
			}
			if first {
				first = false
				if r.Startup != nil {
					r.Startup(r.now().Sub(began) - job.Segments.Duration)
				}
			}
			// Files before the manifest that lists them, as the remux relay does.
			sent := time.Now()
			if err := r.PMS.Send(ctx, http.MethodPost, job.ManifestURL, "", "", bytes.NewReader(k.Manifest.GetMpd()), job.Token); err != nil {
				return refuse(video.ReasonWorkerError, fmt.Errorf("manifest: %w", err))
			}
			if !posted {
				posted = true
				r.Logger.Info("first manifest posted", "session", job.Session, "after", time.Since(wall), "took", time.Since(sent))
			}
		case *videopb.Down_Segment:
			if dash {
				return refuse(video.ReasonWorkerError, errors.New("an HLS segment for a DASH job"))
			}
			s := k.Segment
			if !output {
				output = true
				r.Logger.Info("first output from the pool", "session", job.Session, "after", time.Since(wall))
			}
			if err := plexsession.WriteFile(cwd, s.GetName(), s.GetData(), hlsName); err != nil {
				return refuse(video.ReasonWorkerError, err)
			}
			times := segmentTimes(s)
			if first {
				first = false
				if r.Startup != nil {
					r.Startup(r.now().Sub(began) - (times.End - times.Start))
				}
			}
			var next *time.Duration
			if s.NextStartUs != nil {
				d := time.Duration(s.GetNextStartUs()) * time.Microsecond
				next = &d
			}
			sent := time.Now()
			if err := list.Finished(ctx, times, next); err != nil {
				return refuse(video.ReasonWorkerError, fmt.Errorf("segment list: %w", err))
			}
			if !posted {
				posted = true
				r.Logger.Info("first segment listed", "session", job.Session, "after", time.Since(wall), "took", time.Since(sent))
			}
		case *videopb.Down_Progress:
			p := k.Progress
			if !progressAllowed(p.GetPath(), p.GetQuery()) {
				r.Logger.Warn("dropped a progress report outside Plex's", "path", p.GetPath())
				continue
			}
			// Reported on the reporter's goroutine; an answer that comes
			// at once is waited for, so a throttle holds what follows.
			if answered, idle := rep.send(p.GetPath(), p.GetQuery()); idle {
				select {
				case <-answered:
				case <-time.After(progressWait):
				case <-ctx.Done():
					return refuse(video.ReasonCancelled, ctx.Err())
				}
			}
			if err := hold(); err != nil {
				return err
			}
		case *videopb.Down_Started:
			r.Placements.started(job.Session, k.Started.GetEncoder(), k.Started.GetDecoder())
			r.Logger.Info("video conversion running", "session", job.Session, "worker", c.worker,
				"encoder", k.Started.GetEncoder(), "decoder", k.Started.GetDecoder())
		case *videopb.Down_Done:
			if msg := k.Done.GetError(); msg != "" {
				reason := video.Reason(k.Done.GetReason())
				if reason == "" {
					reason = video.ReasonWorkerError
				}
				return refuse(reason, errors.New(msg))
			}
			return nil
		default:
			return refuse(video.ReasonWorkerError, fmt.Errorf("unexpected %T", k))
		}
	}
}

func segmentTimes(s *videopb.Segment) video.SegmentTimes {
	t := video.SegmentTimes{
		Name:  s.GetName(),
		Start: time.Duration(s.GetStartUs()) * time.Microsecond,
		End:   time.Duration(s.GetEndUs()) * time.Microsecond,
	}
	for _, sp := range s.GetStreams() {
		t.Streams = append(t.Streams, video.Span{
			Stream: int(sp.GetStream()),
			Start:  time.Duration(sp.GetStartUs()) * time.Microsecond,
			End:    time.Duration(sp.GetEndUs()) * time.Microsecond,
		})
	}
	return t
}

// maxSegmentBytes bounds one Down event: a whole segment.
const maxSegmentBytes = 256 << 20

// DialOptions are the relay's gRPC options toward a pool pod: plaintext
// inside the cluster; fixed windows, so a relay that stops reading holds
// the worker's pipeline within about a segment (finding P; a fixed window
// also turns off gRPC's growing ones); and a ping every 10 s of silence
// during a conversion, so a pod whose node lost power ends its job within
// 20 s rather than leave Plex's transcoder waiting on TCP.
func DialOptions() []grpc.DialOption {
	return dialOptions(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 10 * time.Second})
}

func dialOptions(ka keepalive.ClientParameters) []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithInitialWindowSize(1 << 20), grpc.WithInitialConnWindowSize(1 << 22),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxSegmentBytes)),
		grpc.WithKeepaliveParams(ka),
	}
}

// GRPCDialer dials a pool pod with DialOptions.
func GRPCDialer(_ context.Context, addr string) (videopb.VideoClient, io.Closer, error) {
	conn, err := grpc.NewClient(addr, DialOptions()...)
	if err != nil {
		return nil, nil, err
	}
	return videopb.NewVideoClient(conn), conn, nil
}
