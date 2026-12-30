package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"k8s.io/client-go/kubernetes"

	"github.com/mediactl/clusterplex/pkg/logging"
	plexbootstrap "github.com/mediactl/clusterplex/pkg/plex/bootstrap"
	plexdb "github.com/mediactl/clusterplex/pkg/plex/db"
	plexprefs "github.com/mediactl/clusterplex/pkg/plex/prefs"
	plexprovision "github.com/mediactl/clusterplex/pkg/plex/provision"
	"github.com/mediactl/clusterplex/pkg/video/lease"
)

const (
	// envPrefix turns a configuration key into an environment variable:
	// probe-port becomes CLUSTERPLEX_PROBE_PORT.
	envPrefix = "CLUSTERPLEX"
	// prefEnvPrefix introduces a single Plex preference. Everything after it
	// is the preference name, taken verbatim: Plex names are case sensitive,
	// so CLUSTERPLEX_PLEX_PREFERENCE_FriendlyName sets FriendlyName.
	prefEnvPrefix = "CLUSTERPLEX_PLEX_PREFERENCE_"
	// prefFlag repeats to set several preferences: --plex-preference Name=Value.
	prefFlag = "plex-preference"
	// machineIdentifierPref is the Plex preference machineIDKey writes.
	machineIdentifierPref = "MachineIdentifier"
	// prefKey is the configuration-file section holding preferences. It is a
	// list rather than a map because viper lowercases nested map keys, which
	// would turn FriendlyName into friendlyname and silently lose the setting.
	prefKey = "plex.preferences"
	// machineIDKey pins the Plex server identity. It is a first-class setting
	// rather than just another preference because it decides what clients and
	// plex.tv see as the server, and because it is worth validating.
	machineIDKey = "plex.machine-identifier"
	// claimKey is the plex.tv claim code, CLUSTERPLEX_PLEX_CLAIM.
	claimKey = "plex.claim"
	// defaultConfigFile is read when --config is not given. It is optional.
	defaultConfigFile = "/etc/clusterplex/config.yaml"
)

// Config is the manager's runtime configuration. Every field can be set by a
// command-line flag, an environment variable or a YAML file, in that order of
// precedence.
type Config struct {
	PodName   string
	Namespace string

	// Logging is the process's logging options: the --log-* flags, the
	// LOG_LEVEL/LOG_FORMAT environment and the logging: section of the
	// config file, which logging.Root resolves and re-reads every 10 s
	// (the 2026-11-10 structured-logging design §4, §6).
	Logging logging.Options

	// PMSBinary is the Plex Media Server executable.
	PMSBinary string
	// BinDir holds the real helper binaries the shim stands in for.
	BinDir string
	// PlexDir is Plex's own state directory ("Plex Media Server" under the
	// application support dir).
	PlexDir string
	// Postgres is the library database, shared by every pod. It replaces the
	// per-pod replicated SQLite file, so there is no database primary to elect
	// and no local database state to keep.
	Postgres plexdb.Config
	// PostgresDeclared says the library database is declared to
	// CloudNativePG: its schemas and extensions are a Database resource's,
	// which the start waits for and does not create, and a database that
	// came with this image's schema, from the init SQL its Cluster ran, is
	// sent none of the schema files (plexbootstrap.InitDeclaredSchema).
	PostgresDeclared bool
	// BlockPlexTV keeps every pod away from Plex's own services, the lease
	// holder included.
	//
	// For a cluster that is not meant to be published, or one being kept off
	// plex.tv while something is investigated. The packets are dropped, which
	// reads to Plex as an ordinary outage and it serves regardless, but
	// nothing can claim the server or serve remotely while this is set.
	BlockPlexTV bool
	// ExternalURL is the address clients reach the proxy on, or several,
	// comma-separated in the order clients should prefer them: Plex
	// advertises every one as a custom connection (customConnections is a
	// comma-separated list to Plex too), plex.tv hands them all to a client,
	// and the client tries each and keeps the first that answers. Without it
	// Plex offers only the link-local address inside its own namespace, which
	// no client can reach.
	//
	// Leave it empty to take the address from ExternalService, which is the
	// better answer whenever a LoadBalancer is what clients reach. Set it when
	// something the cluster cannot see is in front — a DNS name, an ingress,
	// a certificate — because then that name is the address, not the one the
	// Service happens to hold; and set two when the LAN and the internet reach
	// the server by different names (talos, 2026-11-03: advertised the one
	// LoadBalancer address, so a client on the LAN that used the public name
	// went out through Cloudflare and back in).
	ExternalURL string
	// ExternalService is the Service whose LoadBalancer address Plex
	// advertises when ExternalURL is empty. It is read before every start, so
	// an address the cluster assigns later is picked up without editing
	// anything.
	ExternalService string
	// TranscodeDir is where Plex writes transcode chunks. It has to be
	// per-pod storage: every pod runs Plex and they share one volume for the
	// identity and the metadata, but a session's chunks are written and read
	// back by the single pod serving it, which the proxy pins.
	TranscodeDir string
	// ShimLibrary is the interposer preloaded into Plex so its database calls
	// reach PostgreSQL. Empty leaves Plex on its own SQLite file.
	ShimLibrary string
	// SubreaperBinary wraps Plex so its re-exec is not mistaken for an exit.
	// Empty starts Plex directly. See Supervisor.Subreaper.
	SubreaperBinary string
	// SchemaDir holds the shim's SQL files, from which the databases are
	// prepared before Plex starts; see cmd/manager/bootstrap.go.
	SchemaDir string
	// GuideSocket is the Unix socket the shim asks for a Live TV guide
	// load's copy on, before PMS renames the load onto the guide
	// (listenGuideSocket). A Unix socket path is at most 108 bytes, so it
	// lives in /tmp, not in Plex's state directory.
	GuideSocket string
	// ShadowSyncTables are copied from PostgreSQL into the SQLite shadow of
	// the library before Plex starts, comma-separated; "none" copies nothing.
	ShadowSyncTables string
	// Socket is the unix socket the shim dials.
	Socket string
	// LeaseName is the Kubernetes Lease used for leader election.
	LeaseName string
	// WorkersService is the headless Service that gives pods stable DNS names.
	WorkersService string

	// PMSPort is where Plex listens inside its own network namespace, and
	// where the manager's proxy listens in the pod namespace. Plex offers no
	// way to change it.
	PMSPort int
	// PlexSubnet is the point-to-point link joining the pod namespace to
	// Plex's. Nothing outside the pod sees it, but it still must not collide
	// with a route the pod already has, so it stays configurable.
	PlexSubnet netip.Prefix
	// WorkerPort is the gRPC port on which a worker accepts jobs.
	WorkerPort int
	// RemuxSelector picks the remux pool's pods; empty turns the pool off.
	RemuxSelector string
	// ScanRoute is where the proxy sends a library-scan request of a
	// provisioned section instead of Plex (pkg/plexscan.Diverter): the
	// manager's own /api/v1/scan on the probe port, normally. Empty leaves
	// every scan to Plex.
	ScanRoute string
	// TerminateTLS has the proxy end a client's TLS connection with Plex's
	// own certificate when it has a request to divert, so a plex.direct
	// client's requests are seen as a plain one's are (pkg/proxy
	// terminate.go). Without it a TLS connection passes through unread.
	TerminateTLS bool
	// RemuxPort is the remux workers' gRPC port.
	RemuxPort int
	// VideoSelector picks the GPU pool's pods (pkg/video/relay); empty
	// leaves no pool, and every video conversion is refused, never run on
	// Plex's node.
	VideoSelector string
	// VideoPort is the GPU pool's gRPC port.
	VideoPort int
	// VideoLeaseName is the Lease, in this pod's namespace, that counts the
	// conversions the pool runs for clustarr's transcode admission.
	VideoLeaseName string
	// VideoCPUSelector picks the CPU pool's pods (libx264, PoolCPU), the
	// GPU pool's second chance and, while VideoCPUWhen says so, the pool
	// asked first; empty leaves no CPU pool.
	VideoCPUSelector string
	// VideoCPUWhen is when the CPU pool is asked first: clustarr-busy (while
	// clustarr's intel-work Lease is fresh and above zero), always, never.
	VideoCPUWhen string
	// ClustarrWorkLease is clustarr's intel-work Lease, <namespace>/<name>,
	// which clustarr-busy reads; empty under clustarr-busy is never first.
	ClustarrWorkLease string
	// ProbePort serves the health probes and metrics.
	ProbePort int
	// Pprof serves Go's profiles of the manager under /debug/pprof/ on the
	// probe port. Off unless asked: the port is open to the pod network.
	Pprof bool
	// DrainTimeout is how long a stopping pod lets the client connections it
	// holds finish before Plex is stopped. New connections go to the other
	// pods from the moment the pod starts terminating; this is for the
	// streams already in flight, whose transcode chunks live only here. The
	// pod's terminationGracePeriodSeconds has to cover it plus Plex's own
	// grace.
	DrainTimeout time.Duration

	// Claim is a plex.tv claim code (https://plex.tv/claim), exchanged for
	// the server's token before Plex starts when the server has none or the
	// code is not the one Clustarr.TokenSecret records as spent. From the
	// environment, CLUSTERPLEX_PLEX_CLAIM, filled from a Secret: it is a
	// credential for the few minutes it lasts.
	Claim string

	// Preferences are the Plex settings the manager writes into
	// Preferences.xml before each start. Keys not listed here are left as
	// Plex last wrote them.
	Preferences map[string]string

	// Provision is what the lease holder reconciles into Plex: metadata
	// providers, their agents and the libraries on them.
	Provision plexprovision.Config
	// Clustarr is the clustarr install whose changes Plex follows.
	Clustarr ClustarrConfig
	// LiveTV adds clustarr's IPTVProviders to Plex as DVRs.
	LiveTV LiveTVConfig
	// CompactPosters is the proxy's part in clustarr's compact posters:
	// off, or observing the posters clients ask for (posters.go).
	CompactPosters CompactPostersConfig
	// DiscoverSearch is the proxy's part in a search of the library: the
	// cloud catalogue's titles the library lacks, for the accounts Plex
	// gives no cloud search. Off unless set.
	DiscoverSearch DiscoverSearchConfig
	// ConfigFile is the config file that was read, empty when there was
	// none: plex.discoverSearch is read from it again while the manager
	// runs.
	ConfigFile string
	// CodecPrefetch are the audio codecs, as Plex names them, whose
	// decoders the lease holder has Plex download once it serves
	// (pkg/plex/codecs). Plex downloads one only for a transcode of a file
	// it has analysed, never for a Live TV stream, so without this a tune
	// of a channel whose audio it has no decoder for fails. Empty fetches
	// none.
	CodecPrefetch []string
}

// newFlagSet declares every flag and the default for each setting.
func newFlagSet(lo *logging.Options) *pflag.FlagSet {
	fs := pflag.NewFlagSet("manager", pflag.ContinueOnError)
	fs.String("config", "", "path to a YAML configuration file (default "+defaultConfigFile+" when present)")
	// --log-level, --log-format, --log-add-source, --log-subsystem-level and
	// --log-config, the last defaulting to the config file itself, whose
	// logging: section is the live knob.
	if lo.Format == "" {
		lo.Format = "json"
	}
	logging.BindFlags(fs, lo)
	fs.String("pod-name", "", "name of this pod (usually from the downward API as POD_NAME)")
	fs.String("pod-namespace", "", "namespace of this pod (usually from the downward API as POD_NAMESPACE)")
	fs.String("pms-binary", "/usr/lib/plexmediaserver/Plex Media Server", "Plex Media Server executable")
	fs.String("bin-dir", "/usr/lib/plexmediaserver", "directory holding the real Plex helper binaries")
	fs.String("plex-dir", "/var/lib/plexmediaserver/Library/Application Support/Plex Media Server", "Plex state directory")
	fs.String("socket", "/var/run/clusterplex.sock", "unix socket the shim dials")
	fs.String("lease-name", "cluster-plex-plextv", "Kubernetes Lease electing the pod that talks to plex.tv")
	fs.String("workers-service", "plex-workers", "headless Service giving pods stable DNS names")
	fs.Int("pms-port", 32400, "port Plex Media Server listens on")
	fs.String("plex-subnet", "169.254.1.0/30", "point-to-point subnet joining the pod to Plex's network namespace")
	fs.Int("worker-port", 50051, "gRPC port on which a worker accepts jobs")
	fs.String("remux-selector", "app=plex-remux", "label selector of the remux pool's pods; empty leaves every browser stream to Plex's transcoder")
	fs.Int("remux-port", 50052, "gRPC port of the remux workers")
	fs.String("video-selector", "app=plex-video-transcode", "label selector of the GPU pool's pods; empty refuses every video conversion")
	fs.Int("video-port", 50053, "gRPC port of the GPU pool's pods")
	fs.String("video-lease-name", "cluster-plex-video-transcodes", "Lease counting the GPU pool's conversions, which clustarr's transcode admission yields to")
	fs.String("video-cpu-selector", "", "label selector of the CPU pool's pods (libx264): the GPU pool's second chance, or the first pool asked per --video-cpu-when; empty leaves no CPU pool")
	fs.String("video-cpu-when", "clustarr-busy", "when the CPU pool is asked first: clustarr-busy (clustarr's intel-work Lease is fresh and above zero), always, never")
	fs.String("clustarr-work-lease", "", "clustarr's intel-work Lease as <namespace>/<name>, read under --video-cpu-when=clustarr-busy; empty is never first")
	fs.Bool("proxy-terminate-tls", true, "end a client's TLS connection at the proxy with Plex's own certificate when the proxy diverts requests (library scans, the on-now hubs), so they apply to plex.direct clients; false passes TLS through unread")
	fs.String("scan-route", "", "URL a library scan of a provisioned section is sent to instead of Plex, normally this pod's http://127.0.0.1:<probe-port>/api/v1/scan; empty leaves every scan to Plex")
	fs.Int("probe-port", 8080, "port serving health probes and metrics")
	fs.Bool("pprof", false, "serve Go's profiles of the manager (heap, allocs, cpu, goroutines) under /debug/pprof/ on the probe port, for measuring what it holds and burns; off by default, the probe port being open to the pod network")
	fs.Duration("drain-timeout", 2*time.Minute, "how long a stopping pod lets the client connections it holds finish before Plex is stopped; the pod's termination grace period must cover it plus Plex's own 30s")
	fs.String("postgres-host", "", "host of the shared Plex library database")
	fs.Int("postgres-port", 5432, "port of the shared Plex library database")
	fs.String("postgres-database", "plex", "name of the shared Plex library database")
	fs.String("postgres-user", "plex", "user for the shared Plex library database")
	fs.String("postgres-password", "", "password for the shared Plex library database")
	fs.String("postgres-password-file", "", "a file that holds that password, read each time a connection is opened by the manager and by the shim (PLEX_PG_PASSWORD_FILE): a mounted Secret's key, so a rotated password is followed with no restart; postgres-password stands while it is absent or empty")
	fs.String("postgres-schema", "plex", "schema holding Plex's tables; required, because the shim always interpolates it into search_path")
	fs.Int("postgres-pool-size", 50, "connections the shim keeps open to the library database")
	fs.Int("postgres-pool-max", 100, "most connections the shim will open; the database max_connections must cover this times the pod count")
	fs.Int("postgres-statement-cache", 0, "prepared statements the shim keeps on each connection to the library database, each of whose plans PostgreSQL holds in that connection's backend; 0 leaves the shim's own 128")
	fs.String("postgres-sslmode", "disable", "libpq sslmode for the library database")
	fs.Bool("postgres-cnpg", false, "the library database is declared to CloudNativePG: wait for the schemas and extensions its Database resource states and create none, and send no schema file to a database that came with this image's schema from its Cluster's init SQL")
	fs.Bool("block-plex-tv", false, "keep every pod away from plex.tv, the lease holder included; Plex still serves but cannot be claimed or reached remotely")
	fs.String("plex-transcode-dir", "/transcode", "per-pod directory Plex writes transcode chunks to; it must be the path the pod mounts, not shared storage")
	fs.String("plex-external-url", "", "addresses clients reach the proxy on, advertised to Plex clients in this order, comma-separated, for example https://plex.lan.example.com:443,https://plex.example.com:443; empty takes the one address from plex-external-service")
	fs.String("plex-external-service", "plex-main", "Service whose LoadBalancer address is advertised when plex-external-url is empty")
	fs.String("shim-library", ShimLibrary, "interposer preloaded into Plex so its database calls reach PostgreSQL; empty leaves Plex on its own SQLite file")
	fs.String("plex-subreaper", Subreaper, "wrapper that adopts Plex's re-exec so it is not mistaken for an exit; empty starts Plex directly")
	fs.String("schema-dir", SchemaDir, "directory holding the PostgreSQL shim's SQL files, loaded before Plex starts")
	fs.String("guide-socket", GuideSocket, "Unix socket the PostgreSQL shim asks for a Live TV guide load's copy on, before Plex renames the load onto the guide")
	fs.String("shadow-sync-tables", plexbootstrap.DefaultShadowSyncTables, "tables copied from PostgreSQL into the library's SQLite shadow before Plex starts, comma-separated; none disables")
	fs.String("plex-machine-identifier", "", "UUID pinning the Plex server identity, so it survives a rebuild (default: whatever Plex generated)")
	fs.StringArray(prefFlag, nil, "Plex preference to enforce, as Name=Value (repeatable)")
	fs.String(codecPrefetchKey, defaultCodecPrefetch, "audio codecs, as Plex names them, whose decoders the lease holder has Plex download once it serves, so a Live TV tune never meets a missing one; comma-separated, none disables")
	return fs
}

// loadConfig resolves the configuration from flags, the environment and an
// optional YAML file.
func loadConfig(args []string) (Config, error) {
	var lo logging.Options
	fs := newFlagSet(&lo)
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	// An explicit --config is the file whose logging: section is read,
	// unless --log-config names another.
	if path, _ := fs.GetString("config"); path != "" && !fs.Changed("log-config") {
		lo.ConfigPath = path
	}

	v := viper.New()
	v.SetEnvPrefix(envPrefix)
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_", ".", "_"))
	v.AutomaticEnv()
	if err := v.BindPFlags(fs); err != nil {
		return Config{}, fmt.Errorf("bind flags: %w", err)
	}
	// Read as plex.machine-identifier so the file groups it under plex: with
	// the preferences, while the flag stays --plex-machine-identifier.
	_ = v.BindPFlag(machineIDKey, fs.Lookup("plex-machine-identifier"))
	// The downward API sets these without the prefix.
	_ = v.BindEnv("pod-name", "POD_NAME")
	_ = v.BindEnv("pod-namespace", "POD_NAMESPACE")

	if err := readConfigFile(v, fs); err != nil {
		return Config{}, err
	}

	var errs []error
	port := func(key string) int {
		raw := strings.TrimSpace(v.GetString(key))
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 65535 {
			errs = append(errs, fmt.Errorf("%s: %q is not a valid port (1-65535)", key, raw))
			return 0
		}
		return n
	}

	c := Config{
		Logging:           lo,
		PodName:           v.GetString("pod-name"),
		Namespace:         v.GetString("pod-namespace"),
		PMSBinary:         v.GetString("pms-binary"),
		BinDir:            v.GetString("bin-dir"),
		PlexDir:           v.GetString("plex-dir"),
		Socket:            v.GetString("socket"),
		LeaseName:         v.GetString("lease-name"),
		WorkersService:    v.GetString("workers-service"),
		PMSPort:           port("pms-port"),
		WorkerPort:        port("worker-port"),
		RemuxSelector:     strings.TrimSpace(v.GetString("remux-selector")),
		RemuxPort:         port("remux-port"),
		VideoSelector:     strings.TrimSpace(v.GetString("video-selector")),
		VideoPort:         port("video-port"),
		VideoLeaseName:    strings.TrimSpace(v.GetString("video-lease-name")),
		VideoCPUSelector:  strings.TrimSpace(v.GetString("video-cpu-selector")),
		VideoCPUWhen:      strings.TrimSpace(v.GetString("video-cpu-when")),
		ClustarrWorkLease: strings.TrimSpace(v.GetString("clustarr-work-lease")),
		ScanRoute:         strings.TrimSpace(v.GetString("scan-route")),
		TerminateTLS:      v.GetBool("proxy-terminate-tls"),
		ProbePort:         port("probe-port"),
		Pprof:             v.GetBool("pprof"),
		DrainTimeout:      v.GetDuration("drain-timeout"),
		BlockPlexTV:       v.GetBool("block-plex-tv"),
		ExternalURL:       normalizeExternalURL(v.GetString("plex-external-url")),
		ExternalService:   strings.TrimSpace(v.GetString("plex-external-service")),
		TranscodeDir:      strings.TrimSpace(v.GetString("plex-transcode-dir")),
		ShimLibrary:       v.GetString("shim-library"),
		SubreaperBinary:   v.GetString("plex-subreaper"),
		SchemaDir:         v.GetString("schema-dir"),
		GuideSocket:       v.GetString("guide-socket"),
		ShadowSyncTables:  v.GetString("shadow-sync-tables"),
		Claim:             strings.TrimSpace(v.GetString(claimKey)),
		PostgresDeclared:  v.GetBool("postgres-cnpg"),
		Postgres: plexdb.Config{
			Host:           v.GetString("postgres-host"),
			Port:           port("postgres-port"),
			Database:       v.GetString("postgres-database"),
			User:           v.GetString("postgres-user"),
			Password:       v.GetString("postgres-password"),
			PasswordFile:   strings.TrimSpace(v.GetString("postgres-password-file")),
			Schema:         v.GetString("postgres-schema"),
			PoolSize:       v.GetInt("postgres-pool-size"),
			PoolMax:        v.GetInt("postgres-pool-max"),
			StatementCache: v.GetInt("postgres-statement-cache"),
			SSLMode:        v.GetString("postgres-sslmode"),
		},
	}
	if err := validateExternalURL(c.ExternalURL); err != nil {
		errs = append(errs, err)
	}
	if err := c.Postgres.Validate(); err != nil {
		errs = append(errs, err)
	}
	switch c.VideoCPUWhen {
	case CPUWhenClustarrBusy, CPUWhenAlways, CPUWhenNever:
	default:
		errs = append(errs, fmt.Errorf("video-cpu-when: %q is not one of %s, %s, %s", c.VideoCPUWhen, CPUWhenClustarrBusy, CPUWhenAlways, CPUWhenNever))
	}
	if c.ClustarrWorkLease != "" {
		if ns, name, ok := strings.Cut(c.ClustarrWorkLease, "/"); !ok || ns == "" || name == "" || strings.Contains(name, "/") {
			errs = append(errs, fmt.Errorf("clustarr-work-lease: %q is not <namespace>/<name>", c.ClustarrWorkLease))
		}
	}

	if subnet, perr := netip.ParsePrefix(v.GetString("plex-subnet")); perr != nil {
		errs = append(errs, fmt.Errorf("plex-subnet: %w", perr))
	} else {
		c.PlexSubnet = subnet
	}

	prefs, err := loadPreferences(v, fs, os.Environ())
	if err != nil {
		errs = append(errs, err)
	}
	c.Preferences = prefs

	prov, cl, err := loadProvisioning(v)
	if err != nil {
		errs = append(errs, err)
	}
	c.Provision, c.Clustarr = prov, cl
	lt, err := loadLiveTV(v, cl)
	if err != nil {
		errs = append(errs, err)
	}
	c.LiveTV = lt
	if err := liveTVNeedsOnePod(c.PodName, lt); err != nil {
		errs = append(errs, err)
	}
	cp, err := loadCompactPosters(v)
	if err != nil {
		errs = append(errs, err)
	}
	c.CompactPosters = cp
	ds, err := loadDiscoverSearch(v)
	if err != nil {
		errs = append(errs, err)
	}
	c.DiscoverSearch = ds
	c.ConfigFile = v.ConfigFileUsed()
	codecs, err := codecList(v.Get(codecPrefetchKey))
	if err != nil {
		errs = append(errs, err)
	}
	c.CodecPrefetch = codecs

	if c.PodName == "" || c.Namespace == "" {
		errs = append(errs, errors.New("pod-name and pod-namespace must be set (use the downward API as POD_NAME and POD_NAMESPACE)"))
	}
	return c, errors.Join(errs...)
}

// readConfigFile loads --config, or the default path when it exists.
func readConfigFile(v *viper.Viper, fs *pflag.FlagSet) error {
	path, _ := fs.GetString("config")
	explicit := path != ""
	if !explicit {
		path = defaultConfigFile
		if _, err := os.Stat(path); err != nil {
			return nil
		}
	}
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil {
		return fmt.Errorf("read config file %s: %w", path, err)
	}
	return nil
}

// prefEntry is one entry of the configuration file's preference list.
type prefEntry struct {
	Name  string `mapstructure:"name"`
	Value string `mapstructure:"value"`
}

// loadPreferences merges the three sources, lowest precedence first, and
// checks the result is safe to write to Preferences.xml.
func loadPreferences(v *viper.Viper, fs *pflag.FlagSet, environ []string) (map[string]string, error) {
	prefs := map[string]string{}
	var errs []error

	var entries []prefEntry
	// WeaklyTypedInput so an unquoted YAML value such as `value: 1` is read
	// as the string "1" rather than rejected.
	err := v.UnmarshalKey(prefKey, &entries, viper.DecodeHook(mapstructure.TextUnmarshallerHookFunc()),
		func(dc *mapstructure.DecoderConfig) { dc.WeaklyTypedInput = true })
	if err != nil {
		errs = append(errs, fmt.Errorf("read %s: %w", prefKey, err))
	}
	for _, e := range entries {
		if e.Name == "" {
			errs = append(errs, fmt.Errorf("%s: an entry is missing its name", prefKey))
			continue
		}
		prefs[e.Name] = e.Value
	}

	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, prefEnvPrefix) {
			continue
		}
		prefs[strings.TrimPrefix(name, prefEnvPrefix)] = value
	}

	flagged, _ := fs.GetStringArray(prefFlag)
	for _, kv := range flagged {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			errs = append(errs, fmt.Errorf("--%s %q: expected Name=Value", prefFlag, kv))
			continue
		}
		prefs[name] = value
	}
	// Applied after the three preference sources so it can detect a conflict
	// with a MachineIdentifier declared through any of them.
	if id := strings.TrimSpace(v.GetString(machineIDKey)); id != "" {
		if declared, ok := prefs[machineIdentifierPref]; ok && declared != id {
			errs = append(errs, fmt.Errorf("%s is %q but the %s preference is %q: set one or the other",
				machineIDKey, id, machineIdentifierPref, declared))
		}
		prefs[machineIdentifierPref] = id
	}

	if len(prefs) == 0 {
		prefs = nil
	}
	if err := plexprefs.Validate(prefs); err != nil {
		errs = append(errs, err)
	}
	return prefs, errors.Join(errs...)
}

// normalizeExternalURL is the comma-separated list as Plex reads it: each
// address trimmed, none empty, in the order given.
func normalizeExternalURL(raw string) string {
	var out []string
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, ",")
}

// validateExternalURL rejects an address Plex would advertise to clients but
// clients could not use. Plex hands the string over unexamined, so a bad one
// surfaces only as clients failing to connect; in a list every address is
// checked, since one bad entry fails the clients that happen to try it.
func validateExternalURL(raw string) error {
	for _, s := range strings.Split(raw, ",") {
		if s == "" {
			continue
		}
		u, err := url.Parse(s)
		if err != nil {
			return fmt.Errorf("plex-external-url: %w", err)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("plex-external-url: %q needs an http:// or https:// scheme", s)
		}
		if u.Host == "" {
			return fmt.Errorf("plex-external-url: %q has no host", s)
		}
	}
	return nil
}

// EnforcedPreferences is everything written into Preferences.xml on every
// start: what cluster-plex chooses by default, what the operator declared
// over it, and the settings this architecture fixes applied over the top. The
// order matters — a declared value beats a default, and the forced ones win —
// though declaring a forced one is refused at load, so it should never come
// to that.
//
// externalURL is passed in rather than read from the config because it is not
// always configuration: with plex-external-url empty it is the Service's
// address, which only the cluster knows and which can change. An empty one
// leaves whatever Plex already advertises alone.
func (c Config) EnforcedPreferences(externalURL string) map[string]string {
	prefs := plexprefs.Defaults()
	maps.Copy(prefs, c.Preferences)
	maps.Copy(prefs, plexprefs.Enforced(externalURL, c.TranscodeDir, c.LiveTV.Enabled))
	return prefs
}

// PodDNS is this pod's stable name through the headless Service.
func (c Config) PodDNS() string {
	return fmt.Sprintf("%s.%s.%s.svc.cluster.local", c.PodName, c.WorkersService, c.Namespace)
}

// PMSAddr is how other pods reach this node's Plex Media Server.
func (c Config) PMSAddr() string { return fmt.Sprintf("%s:%d", c.PodDNS(), c.PMSPort) }

// CodecsDir is where Plex keeps the codecs it downloads, a folder per
// transcoder build and platform.
func (c Config) CodecsDir() string { return filepath.Join(c.PlexDir, "Codecs") }

// PIDFile is where Plex records its pid.
func (c Config) PIDFile() string { return filepath.Join(c.PlexDir, "plexmediaserver.pid") }

// PreferencesFile is Plex's settings file.
func (c Config) PreferencesFile() string { return filepath.Join(c.PlexDir, "Preferences.xml") }

// DatabasesDir is where Plex keeps database files it still writes locally,
// such as its blob cache. The library itself is in PostgreSQL.
func (c Config) DatabasesDir() string {
	return filepath.Join(c.PlexDir, "Plug-in Support", "Databases")
}

const (
	codecPrefetchKey = "plex-codec-prefetch"
	// defaultCodecPrefetch is what Live TV streams carry: AAC on most IPTV,
	// AC-3 and E-AC-3 on broadcast, MP2 on DVB, MP3 on a few.
	defaultCodecPrefetch = "aac,ac3,eac3,mp2,mp3"
)

// codecName is a codec as Plex names it: aac, eac3, pcm_s16le.
var codecName = regexp.MustCompile(`^[a-z0-9_]+$`)

// codecList reads plex-codec-prefetch: a comma- or space-separated string
// (the flag, the environment) or a YAML list (the file). "none" is empty.
func codecList(raw any) ([]string, error) {
	var names []string
	switch r := raw.(type) {
	case nil:
	case string:
		names = strings.FieldsFunc(r, func(c rune) bool { return c == ',' || unicode.IsSpace(c) })
	case []string:
		names = r
	case []any:
		for _, e := range r {
			names = append(names, fmt.Sprint(e))
		}
	default:
		return nil, fmt.Errorf("%s: %v is neither a list nor a comma-separated string", codecPrefetchKey, raw)
	}
	var out []string
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		switch {
		case n == "":
		case n == "none":
			if len(names) > 1 {
				return nil, fmt.Errorf("%s: none cannot be listed beside codecs", codecPrefetchKey)
			}
		case !codecName.MatchString(n):
			return nil, fmt.Errorf("%s: %q is not a codec name as Plex names them (aac, eac3)", codecPrefetchKey, n)
		case !slices.Contains(out, n):
			out = append(out, n)
		}
	}
	return out, nil
}

// The values of --video-cpu-when: when the CPU pool is asked for a
// conversion before the GPU pool.
const (
	CPUWhenClustarrBusy = "clustarr-busy" // while clustarr's intel-work Lease is fresh and above zero
	CPUWhenAlways       = "always"
	CPUWhenNever        = "never" // the CPU pool is only the GPU pool's second chance
)

// cpuFirst is the video relay's CPUFirst for this configuration: always
// or never by value, else clustarr's intel-work Lease read per conversion
// (lease.Work.Busy), a Lease that cannot be read logged and read as not
// busy, so the GPU pool is asked first and nothing is refused; no Lease
// named under clustarr-busy is never first.
func (c Config) cpuFirst(k kubernetes.Interface, log *slog.Logger) func(context.Context) bool {
	switch c.VideoCPUWhen {
	case CPUWhenAlways:
		return func(context.Context) bool { return true }
	case CPUWhenNever:
		return func(context.Context) bool { return false }
	}
	ns, name, ok := strings.Cut(c.ClustarrWorkLease, "/")
	if !ok || ns == "" || name == "" {
		log.Warn("the CPU video pool is never asked first: --video-cpu-when is clustarr-busy and no --clustarr-work-lease names clustarr's Lease; it is the GPU pool's second chance only")
		return func(context.Context) bool { return false }
	}
	w := &lease.Work{Client: k, Namespace: ns, Name: name}
	return func(ctx context.Context) bool {
		busy, err := w.Busy(ctx)
		if err != nil {
			log.Warn("read clustarr's intel-work lease; the GPU pool is asked first", "lease", c.ClustarrWorkLease, "err", err)
			return false
		}
		return busy
	}
}
