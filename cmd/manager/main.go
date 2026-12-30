// The manager runs in every Plex pod. It gives Plex its own network namespace,
// supervises it, fronts it with a TCP proxy, answers the media proxy's
// questions about the library, and runs the helper binaries the shim
// intercepts.
//
// The library itself lives in PostgreSQL, shared by every pod, so there is no
// database to replicate and no primary to elect. The lease that remains elects
// the one pod allowed to hold the connection to plex.tv, because every pod
// shares a single server identity.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	plexlogs "github.com/mediactl/clusterplex/pkg/plex/logs"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/pflag"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	"github.com/mediactl/clusterplex/pkg/lease"
	"github.com/mediactl/clusterplex/pkg/logging"
	plexdb "github.com/mediactl/clusterplex/pkg/plex/db"
	plexnet "github.com/mediactl/clusterplex/pkg/plex/net"
	plexprefs "github.com/mediactl/clusterplex/pkg/plex/prefs"
	plexroute "github.com/mediactl/clusterplex/pkg/plex/route"
	"github.com/mediactl/clusterplex/pkg/plex/servertoken"
	"github.com/mediactl/clusterplex/pkg/plexcert"
	"github.com/mediactl/clusterplex/pkg/plexhubs"
	"github.com/mediactl/clusterplex/pkg/plexscan"
	"github.com/mediactl/clusterplex/pkg/plexsession"
	"github.com/mediactl/clusterplex/pkg/proxy"
	"github.com/mediactl/clusterplex/pkg/telemetry"
	videolease "github.com/mediactl/clusterplex/pkg/video/lease"
)

// Manager holds the pod-wide state and dependencies.
type Manager struct {
	Config    Config
	Logger    *slog.Logger
	Tracer    trace.Tracer
	Metrics   *telemetry.Metrics
	K8sClient kubernetes.Interface
	DB        *plexdb.DB
	// pool is the same connection, unwrapped, for the bootstrap: it needs to
	// run statements and multi-row queries rather than single-row lookups.
	pool *plexdb.Pool
	// sections are the provisioned sections the projection owns, by Plex
	// key (recordSections); watcher is the clustarr watch the lease holder
	// runs, which answers a scan request (ReconcileSection).
	sections sectionRecord
	watcher  *clustarrwatch.Watcher
	// reconciler, when set, answers scans instead of the watcher (tests);
	// tokenValid replaces the Plex token check (tests).
	reconciler sectionReconciler
	tokenValid func(ctx context.Context, token string) bool
	// plexTVURL is plex.tv's address for the plex.tv relay; empty is
	// plex.tv itself (tests).
	plexTVURL string
	keysCache
	// pushed, when set, answers the library routes instead of the watcher
	// (tests).
	pushed pushedLibrary

	sup       *Supervisor
	publisher *plexroute.Publisher
	elector   *lease.Elector
	egress    *plexnet.EgressGuard
	// startInPlexNS starts a process inside Plex's network namespace: Plex
	// itself, and every helper job. See execServices for why a job must not
	// start anywhere else.
	startInPlexNS func(*exec.Cmd) error
	// plexAddr reaches Plex inside its network namespace, bypassing the proxy.
	// Anything asking "is Plex up?" has to use this: in the pod namespace the
	// proxy holds Plex's port, and it answers whether Plex is running or not.
	plexAddr string
	// plexLive reaches Plex as its own transcoder does: on loopback inside
	// its namespace, which a Live TV session is served on alone (the video
	// relay's Live).
	plexLive     plexsession.PMS
	shimServer   *grpc.Server
	workerServer *grpc.Server
	// videoCount publishes the GPU pool's conversions in a Lease; nil
	// without a pool.
	videoCount *videolease.Counter
	// onPlexLost gives this pod up. Both ways of losing Plex end here: the
	// supervisor seeing it exit, and the health watch seeing it stop
	// answering. Tests replace it; in the manager it restarts the container.
	onPlexLost func(err error)
	// stopHealth ends the health watch started for the current leadership.
	// A pod that loses the lease stops Plex on purpose, and the watch has to
	// go with it: left running it finds Plex gone and restarts the container
	// over what is really a clean handover. Guarded by mu.
	stopHealth context.CancelFunc
	// stopLeader ends the provisioner and the clustarr watcher started on
	// winning the Lease. Guarded by mu.
	stopLeader context.CancelFunc
	// provisionEvery is the provisioner's resync period; zero is 10m.
	provisionEvery time.Duration
	// declared is the stored declaration from clustarr (declared.go).
	declared declaredState
	// leaderParent is the context the lease holder's work last started
	// under, which a changed declaration restarts it under. Guarded by mu.
	leaderParent context.Context
	// tokenSyncEvery is how often the lease holder holds the Secret and
	// Preferences.xml to one account; zero is defaultTokenSyncEvery.
	tokenSyncEvery time.Duration
	// claimExchange trades a claim code with plex.tv; nil is plex.tv itself.
	claimExchange servertoken.Exchange
	// Dynamic reads clustarr's objects; nil unless Clustarr or LiveTV is
	// enabled.
	Dynamic dynamic.Interface
	// liveTV is every pod's feed of clustarr's IPTVProviders
	// (startLiveTV); nil unless LiveTV is enabled.
	liveTV *liveTVFeed
	// guides is what copyGuides has seen of the pod's guide files.
	guides guideCopies
	// guideWriter is the Live TV guides' writer file (guidewriter.go).
	guideWriter guideWriterState
	// cloud builds the Plex cloud guides when the managers build them
	// (plex.liveTV.cloudGuide "manager"; cloudguide.go), nil otherwise.
	cloud *cloudGuides
	// xmltv builds the XMLTV DVRs' guides when the managers build them
	// (plex.liveTV.xmltvGuide "manager"; xmltvguide.go), nil otherwise.
	xmltv *xmltvGuides

	mu         sync.RWMutex
	isReady    bool
	isStarting bool
	// role is what this pod's plex-role label last said, so a transition can
	// be told from a repeat. Guarded by mu.
	role string
	// runsPlex is whether this pod is one that serves Plex, as opposed to a
	// worker that only takes transcode jobs. A worker is ready as soon as it
	// has a role; a pod serving Plex is not ready until Plex answers.
	runsPlex bool
	// plexServing is whether Plex last answered a request. It starts false, so
	// winning the election is never on its own enough to take traffic.
	plexServing bool
	// pmsStarted is when PMS last started, for Live TV's restarts.
	pmsStarted time.Time
}

func main() {
	// A cloud guide's build Job runs the manager's image as its own
	// process (cloudguidejob.go): no Plex, no lease, no Kubernetes.
	if len(os.Args) > 1 && os.Args[1] == guideBuildCommand {
		os.Exit(runGuideBuild(os.Args[2:]))
	}
	os.Exit(run())
}

// newRoot builds the manager's root logger from cfg.Logging, writing to
// out, installed on ctx: service manager under cluster-plex, the config
// file watched under ctx. The logger it returns is the context's.
func newRoot(ctx context.Context, cfg Config, out io.Writer) (context.Context, *slog.Logger, error) {
	lo := cfg.Logging
	lo.Output = out
	return logging.Root(ctx, lo, logging.ServiceFor("manager"))
}

// bridgeKlog sends client-go's klog lines through root under the client-go
// subsystem, so a watch failure is one record with err, never klog's own
// text format on stderr.
func bridgeKlog(root *slog.Logger) {
	klog.SetLogger(logging.LogrBridge(logging.SubsystemLogger(root, "client-go")))
}

// run wires the manager and blocks until SIGTERM; it returns the exit code.
func run() int {
	cfg, err := loadConfig(os.Args[1:])
	if err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return 0
		}
		logging.New(logging.Options{Output: os.Stdout}).Error("invalid configuration", "err", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// The one logger the process runs with (the 2026-11-10 design §4, §5):
	// the contract's record, service manager under cluster-plex, levels from
	// the config file's logging: section re-read while it runs; client-go's
	// klog lines join it under their own subsystem.
	ctx, logger, err := newRoot(ctx, cfg, os.Stdout)
	if err != nil {
		logging.New(logging.Options{Output: os.Stdout}).Error("logging", "err", err)
		return 2
	}
	bridgeKlog(logger)
	tracer, metrics := telemetry.InitTelemetry()
	metrics.Activity.Logger = logging.SubsystemLogger(logger, "activity")
	otelShutdown, signals, err := telemetry.OTel{
		ServiceName: "manager", PodName: cfg.PodName, Namespace: cfg.Namespace,
		Gatherer: prometheus.DefaultGatherer, Logger: logger,
	}.Setup(ctx)
	switch {
	case err != nil:
		// Plex serves without it: an exporter is not worth an outage.
		logger.Error("OpenTelemetry export is off", "err", err)
	case signals.Traces || signals.Metrics:
		logger.Info("exporting OpenTelemetry over OTLP", "traces", signals.Traces, "metrics", signals.Metrics)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := otelShutdown(ctx); err != nil {
			logger.Warn("flush OpenTelemetry", "err", err)
		}
	}()

	restCfg, err := newRestConfig()
	if err != nil {
		logger.Error("load kubernetes config", "err", err)
		return 1
	}
	k8sClient, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		logger.Error("build kubernetes client", "err", err)
		return 1
	}

	// Plex's own transcodes run on this pod's node, which the activity
	// monitor labels them with; a pool conversion takes its pod's.
	if pod, err := k8sClient.CoreV1().Pods(cfg.Namespace).Get(ctx, cfg.PodName, metav1.GetOptions{}); err != nil {
		logger.Warn("read this pod's node", "err", err)
	} else {
		metrics.Activity.SetNode(pod.Spec.NodeName)
	}

	pool, err := plexdb.Open(ctx, cfg.Postgres)
	if err != nil {
		logger.Error("connect to the library database", "database", cfg.Postgres.String(), "err", err)
		return 1
	}
	defer pool.Close()
	logger.Info("library database configured", "database", cfg.Postgres.String())

	if err := checkShim(cfg); err != nil {
		// Without it Plex quietly uses its own SQLite file, which would look
		// like an empty library rather than a failure.
		logger.Error("the PostgreSQL shim is not available", "err", err)
		return 1
	}

	m := &Manager{
		Config:     cfg,
		Logger:     logger,
		Tracer:     tracer,
		Metrics:    metrics,
		K8sClient:  k8sClient,
		DB:         &plexdb.DB{Querier: pool},
		pool:       pool,
		isStarting: true,
	}
	if cfg.Clustarr.Enabled || cfg.LiveTV.Enabled {
		if m.Dynamic, err = dynamic.NewForConfig(restCfg); err != nil {
			logger.Error("build the clustarr client", "err", err)
			return 1
		}
	}
	m.publisher = &plexroute.Publisher{
		Client: k8sClient, Namespace: cfg.Namespace, LeaseName: cfg.LeaseName, Pod: cfg.PodName,
	}

	// Plex gets its own network namespace so it can keep binding 32400 and
	// 32401 without taking them from the pod, where the proxy now wants 32400.
	// This is provisioned on every pod rather than on election: a veth pair
	// costs nothing, and a failure here is much easier to act on at boot than
	// during a failover.
	plexNet, err := plexnet.Provision(ctx, plexnet.Config{
		Subnet:   cfg.PlexSubnet,
		PlexPort: cfg.PMSPort,
		// This is process start, so a veth already holding the name is one a
		// previous container in this same pod left behind: the pod's network
		// namespace outlives the container inside it. Without this the pod
		// crash-loops for ever after its first restart, whatever caused it.
		ReclaimStaleLink: true,
	}, logging.SubsystemLogger(logger, "net"))
	if err != nil {
		// Fatal, unlike the port redirect it replaces. Starting Plex without
		// its namespace would have it bind the proxy's port and die with the
		// reason recorded only in its own log.
		logger.Error("provision Plex network namespace", "err", err)
		return 1
	}
	defer func() {
		if err := plexNet.Close(); err != nil {
			logger.Error("tear down Plex network namespace", "err", err)
		}
	}()
	// Everything that needs to reach Plex directly, rather than through the
	// proxy, uses this address.
	m.plexAddr = plexNet.PlexAddrPort().String()
	m.plexLive = plexsession.PMS{
		Addr: "http://" + plexNet.LoopbackAddrPort().String(),
		HTTP: &http.Client{Transport: &http.Transport{DialContext: plexNet.DialContext}},
	}
	m.startInPlexNS = plexNet.StartProcess

	// Only the lease holder may reach plex.tv. Every pod shares one server
	// identity, and several holding that connection at once makes the identity
	// appear to move between addresses, which breaks remote access.
	m.egress = &plexnet.EgressGuard{
		Blocklist: plexNet.Blocklist(),
		BlockAll:  cfg.BlockPlexTV,
		Logger:    logging.SubsystemLogger(logger, "net.egress"),
	}

	divert := diverters(scanDiverter(cfg.ScanRoute), onNowDiverter(&cfg, plexNet.PlexAddrPort().String()), m.postersDiverter(ctx, plexNet.PlexAddrPort().String()), m.searchDiverter(ctx, plexNet.PlexAddrPort().String()))
	m.sup = &Supervisor{
		Binary:    cfg.PMSBinary,
		Subreaper: cfg.SubreaperBinary,
		StateDir:  cfg.PlexDir,
		PIDFile:   cfg.PIDFile(),
		Env:       shimEnv(os.Environ(), cfg),
		Logger:    logging.SubsystemLogger(logger, "supervisor"),
		// Plex's own log files, read into the manager's records and deleted
		// once read (the 2026-11-10 structured-logging design §4).
		Logs: &plexlogs.Tailer{
			Dir: filepath.Join(cfg.PlexDir, "Logs"), Logger: logger,
			Metrics: plexlogs.NewMetrics(prometheus.DefaultRegisterer),
		},
		Grace:        defaultGrace,
		Drain:        cfg.DrainTimeout,
		StartProcess: m.startInPlexNS,
		Preferences: func(ctx context.Context) error {
			// Resolved here rather than at load because the address is the
			// cluster's to assign: a LoadBalancer that had none when the
			// manager started has one by the next start.
			prefs := m.enforcedPreferences(m.externalURL(ctx))
			changed, err := plexprefs.Apply(cfg.PreferencesFile(), prefs)
			if err != nil {
				return err
			}
			if len(changed) > 0 {
				logger.Info("applied Plex preferences", "file", cfg.PreferencesFile(), "changed", changed)
			}
			return m.settleServerToken(ctx)
		},
		Proxy: &proxy.TCP{
			// The proxy takes Plex's own port in the pod namespace. Anything
			// reaching the pod for 32400 — the Service, a worker's progress
			// callback, a client following Plex's advertisement — lands here,
			// with no redirect rule to install and nothing to bypass.
			Listen:       fmt.Sprintf(":%d", cfg.PMSPort),
			Target:       plexNet.PlexAddrPort().String(),
			Logger:       logging.SubsystemLogger(logger, "proxy"),
			OnConnChange: func(delta int) { metrics.ProxyConnections.Add(float64(delta)) },
			// A library scan of a provisioned section is a reconcile of
			// clustarr's projection, not Plex's walk (spec 2026-10-15 §5):
			// the proxy sends it to the scan route, and only a plain-HTTP
			// client's; a TLS client's reaches Plex until the proxy can
			// terminate with Plex's own certificate.
			Divert: divert,
			// With something to divert, a TLS client's connection ends here
			// with Plex's own certificate, so its requests are offered too.
			Terminate: terminator(&cfg, divert),
		},
		BeforeStart:      m.prepareGuides,
		OnUnexpectedExit: func(err error) { m.plexLost(err) },
	}
	// Losing Plex means restarting Plex, not replacing the pod.
	//
	// Plex can die without the supervisor learning of it — it runs under a
	// subreaper that stays alive while any descendant does, so cmd.Wait blocks
	// and OnUnexpectedExit never fires — and the health watch is what notices.
	// Replacing the pod for that cost about forty seconds and re-ran the init
	// script and the election on the way back, for a process that takes
	// seconds to start.
	//
	// The pod is still replaced when Plex cannot stay up, because a pod
	// restarting a process that dies again immediately serves nothing while
	// looking like it is coping.
	var restarts plexRestarts
	var giveUp sync.Once
	m.onPlexLost = func(err error) {
		if restarts.record(time.Now()) {
			giveUp.Do(func() {
				logger.Error("Plex keeps dying; exiting so the pod restarts",
					"restarts", plexRestartLimit, "within", plexRestartWindow, "err", err)
				m.shutdown(context.Background())
				os.Exit(1)
			})
			return
		}
		logger.Error("Plex stopped serving; restarting it", "err", err)
		if err := m.sup.Restart(ctx); err != nil {
			// Nothing else is going to fix this, and a pod that cannot start
			// Plex should not stay up pretending otherwise.
			giveUp.Do(func() {
				logger.Error("cannot restart Plex; exiting so the pod restarts", "err", err)
				m.shutdown(context.Background())
				os.Exit(1)
			})
		}
	}

	go m.serveProbes()
	if err := m.startExecServers(ctx); err != nil {
		logger.Error("start job listeners", "err", err)
		return 1
	}
	if m.videoCount != nil {
		go m.videoCount.Run(ctx)
	}
	if cfg.LiveTV.Enabled && m.Dynamic != nil {
		// Before Plex: PMS asks its devices for their lineups at start.
		m.startLiveTV(ctx)
	}
	if m.Config.LiveTV.Enabled && m.Config.LiveTV.XMLTVGuide == XMLTVGuideManager {
		// Made before the election, whose win starts the builder, and
		// before the guide socket, which asks it whose loads are refused.
		// No pod fetches for it: the holder caches each XMLTV as it builds.
		m.xmltv = newXMLTVGuides(m)
	}
	// Every pod, Live TV managed or not: any DVR's guide is served from
	// PostgreSQL, and PMS loads it into a SQLite file of its own. The shim
	// asks for the copy at PMS's rename over the guide socket, which listens
	// before PMS starts; the poll is the fallback for a rename it never sees.
	if ln, err := m.listenGuideSocket(); err != nil {
		logger.Warn("Live TV: the guide socket; loads are copied on the poll alone", "err", err)
	} else {
		go m.serveGuideSocket(ctx, ln)
	}
	if m.Config.LiveTV.Enabled && m.Config.LiveTV.CloudGuide == CloudGuideManager {
		// Made before the election, whose win starts the builder.
		m.cloud = newCloudGuides(m)
	}
	m.runPlex(ctx)
	m.warnSuperseded()
	go m.holdDeclaredPrefs(ctx)
	go m.watchGuideLoads(ctx)
	go m.copyGuideLoads(ctx)
	if m.cloud != nil {
		// Every serving pod fetches its share of the cloud guides' answers.
		go m.cloud.runFetcher(ctx)
	}
	if cfg.LiveTV.Enabled && m.Dynamic != nil {
		go m.watchLiveTVRestart(ctx)
		go m.endStaleGrabs(ctx)
	}

	<-ctx.Done()
	logger.Info("shutting down")
	stopCtx, cancel := context.WithTimeout(context.Background(), cfg.DrainTimeout+defaultGrace+5*time.Second)
	defer cancel()
	m.shutdown(stopCtx)
	return 0
}

// scanDiverter is the proxy's Divert for the configured scan route; none
// when the route is empty, which leaves every scan to Plex.
func scanDiverter(route string) proxy.Divert {
	if route == "" {
		return nil
	}
	return plexscan.Diverter(route, nil)
}

// terminator is the proxy's Terminate: Plex's own certificate, read from its
// data directory, when there is a divert to offer requests to and
// --proxy-terminate-tls is not off; nil otherwise.
func terminator(cfg *Config, divert proxy.Divert) proxy.Terminate {
	if divert == nil || !cfg.TerminateTLS {
		return nil
	}
	store := &plexcert.Store{Dir: cfg.PlexDir}
	return store.For
}

// onNowDiverter is the proxy's Divert adding the on-now hubs to an XMLTV
// guide's What's On list (pkg/plexhubs); none when plex.liveTV.onNowHubs is false.
func onNowDiverter(cfg *Config, plexAddr string) proxy.Divert {
	if !cfg.LiveTV.AddsOnNowHubs() {
		return nil
	}
	return plexhubs.Diverter(plexAddr, nil)
}

// diverters offers a request to each divert in turn; nil when there is none.
func diverters(all ...proxy.Divert) proxy.Divert {
	var set []proxy.Divert
	for _, d := range all {
		if d != nil {
			set = append(set, d)
		}
	}
	if len(set) == 0 {
		return nil
	}
	return func(ctx context.Context, req *http.Request) (*http.Response, bool) {
		for _, d := range set {
			if resp, claimed := d(ctx, req); claimed {
				return resp, true
			}
		}
		return nil, false
	}
}

func (m *Manager) serveProbes() {
	addr := fmt.Sprintf(":%d", m.Config.ProbePort)
	m.Logger.Info("probe and metrics server listening", "addr", addr)
	srv := &http.Server{Addr: addr, Handler: m.probeHandler(), ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		m.Logger.Error("probe server stopped", "err", err)
	}
}

// patchPod applies a strategic merge patch to this pod.
func (m *Manager) patchPod(ctx context.Context, payload []byte) (any, error) {
	return m.K8sClient.CoreV1().Pods(m.Config.Namespace).
		Patch(ctx, m.Config.PodName, types.StrategicMergePatchType, payload, metav1.PatchOptions{})
}

func newRestConfig() (*rest.Config, error) {
	cfg, err := rest.InClusterConfig()
	if err == nil {
		return cfg, nil
	}
	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig == "" {
		kubeconfig = os.ExpandEnv("$HOME/.kube/config")
	}
	return clientcmd.BuildConfigFromFlags("", kubeconfig)
}
