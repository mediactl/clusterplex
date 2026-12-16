package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mediactl/clusterplex/pkg/clustarrlib"
	"github.com/mediactl/clusterplex/pkg/logging"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	"github.com/mediactl/clusterplex/pkg/plex/activity"
	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
	plexdb "github.com/mediactl/clusterplex/pkg/plex/db"
	plexprovision "github.com/mediactl/clusterplex/pkg/plex/provision"
	"github.com/mediactl/clusterplex/pkg/plexproject"
	"github.com/mediactl/clusterplex/pkg/plexseed"
)

const (
	defaultProvisionEvery = 10 * time.Minute
	provisionBackoffStart = 30 * time.Second
	// libraryCountEvery is how often the lease holder counts the library,
	// and libraryCountRetry how soon it tries again after a failure (Plex
	// not up yet after the Lease was won).
	libraryCountEvery   = 5 * time.Minute
	libraryCountRetry   = 30 * time.Second
	libraryCountTimeout = 30 * time.Second
)

// pms is this pod's Plex, reached inside its namespace, as the server.
func (m *Manager) pms() *plexapi.Client {
	return &plexapi.Client{BaseURL: "http://" + m.plexAddr, Token: m.plexToken}
}

// startLeaderWork starts what only the Lease holder does to Plex's
// configuration: one writer at a time for providers, agents and libraries,
// one watcher of clustarr rather than one per pod, and one writer of the
// server token's Secret. It also counts the library, which every pod would
// count the same, and has Plex fetch the decoders Live TV needs, which only
// the pod reaching plex.tv can.
func (m *Manager) startLeaderWork(ctx context.Context) {
	store := m.tokenStore()
	m.stopLeaderWork()
	if m.xmltv != nil {
		// Before this pod writes any guide (holdsLease): the guides a build
		// installed are the managers' before the converger names them, so
		// the poll never copies a load PMS left over one.
		m.learnBuiltOnLease(ctx)
	}
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.stopLeader = cancel
	m.leaderParent = parent
	m.mu.Unlock()

	// Always: a declaration from clustarr may come at any time, and the
	// loop idles while there is nothing to provision.
	go m.provisionLoop(ctx)
	if m.Config.Clustarr.Enabled && m.Dynamic != nil {
		go m.watchClustarr(ctx)
		go m.collectionsLoop(ctx)
	}
	if m.Config.LiveTV.Enabled && m.Dynamic != nil {
		go m.liveTVLoop(ctx)
	}
	go m.keepGuideWriter(ctx)
	if m.cloud != nil {
		go m.cloud.runBuilder(ctx)
	}
	if m.xmltv != nil {
		go m.xmltv.runBuilder(ctx)
	}
	if m.Config.LiveTV.TrimsAired() {
		go m.trimBuiltGuides(ctx)
	}
	if store != nil {
		go m.keepServerToken(ctx, store)
	}
	if m.prefetchesCodecs() {
		go m.prefetchCodecs(ctx)
	}
	go m.countLibrary(ctx)
}

// learnBuiltTimeout bounds the lease winner's listing of the built guides.
const learnBuiltTimeout = 30 * time.Second

// learnBuiltOnLease has the XMLTV builder learn the guides a build
// installed, as a PMS start does (prepareGuides), for a pod that wins the
// lease after its PMS started. As there, a listing that fails makes every
// XMLTV guide the managers' until a later one succeeds, which the builder
// tries at each pass.
func (m *Manager) learnBuiltOnLease(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, learnBuiltTimeout)
	defer cancel()
	if err := m.xmltv.learnBuilt(ctx, m.connectGuides); err != nil {
		m.Logger.Warn("Live TV: list the guides the managers built at the lease's win; every XMLTV guide is theirs until a listing succeeds", "err", err)
	}
}

// stopLeaderWork ends it; safe to call when nothing runs.
func (m *Manager) stopLeaderWork() {
	m.mu.Lock()
	cancel := m.stopLeader
	m.stopLeader = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// countLibrary reports the library's size, as Tautulli's library statistics
// do, until the Lease is let go. Every pod reads the same database, so the
// counts come from the holder alone and sum across pods as they should.
func (m *Manager) countLibrary(ctx context.Context) {
	act := m.Metrics.Activity
	defer act.ClearLibrary()
	for {
		rctx, cancel := context.WithTimeout(ctx, libraryCountTimeout)
		counts, err := activity.ReadLibrary(rctx, m.pms())
		cancel()
		if ctx.Err() != nil {
			return
		}
		wait := libraryCountEvery
		if err != nil {
			m.Logger.Debug("count the library", "err", err)
			wait = libraryCountRetry
		}
		if err == nil || len(counts) > 0 {
			act.SetLibrary(counts)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (m *Manager) provisionLoop(ctx context.Context) {
	log := logging.SubsystemLogger(m.Logger, "provision")
	p := &plexprovision.Provisioner{
		PMS: m.pms(), Logger: log,
		Drift: func(lib string, drifted bool) {
			v := 0.0
			if drifted {
				v = 1
			}
			m.Metrics.LibraryAgentDrift.WithLabelValues(lib).Set(v)
		},
	}
	every := m.provisionEvery
	if every <= 0 {
		every = defaultProvisionEvery
	}
	backoff := min(provisionBackoffStart, every)
	for {
		// What to provision is read each pass: a stored declaration from
		// clustarr, else the values (declared.go).
		p.Config = m.provision()
		if len(p.Config.Providers) == 0 && len(p.Config.Libraries) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
			continue
		}
		m.declared.provisionMu.Lock()
		res, err := p.Run(ctx)
		m.declared.provisionMu.Unlock()
		if ctx.Err() != nil {
			return
		}
		m.Metrics.ProvisionRuns.WithLabelValues(string(res)).Inc()
		if keys := p.Keys(); keys != nil && m.pool != nil {
			m.recordSections(keys, m.locationsOf(ctx))
		}
		wait := every
		switch {
		case err != nil:
			// Plex not up yet after the Lease was won lands here too.
			log.Warn("provisioning failed; retrying", "err", err, "in", backoff)
			wait, backoff = backoff, min(backoff*2, every)
		case res == plexprovision.Pending:
			wait, backoff = backoff, min(backoff*2, every)
		default:
			backoff = min(provisionBackoffStart, every)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// envClustarrLibraryDSN names the address of clustarr's library store: the
// Postgres its MediaFiles and Episodes are rows in since they stopped being
// custom resources (clustarr ADR-0024). It carries a password, so it comes
// from the environment (a Secret), never the config file.
const envClustarrLibraryDSN = "CLUSTARR_LIBRARY_DSN"

// clustarrLibrary opens clustarr's library store and answers the source of
// each kind it holds there. With no address it answers nil: every kind is
// then read from the apiserver, which only a clustarr older than its
// ADR-0024 still serves.
func (m *Manager) clustarrLibrary(ctx context.Context) (func(schema.GroupVersionResource) *clustarrlib.Source, func()) {
	log := logging.SubsystemLogger(m.Logger, "clustarr.watch")
	dsn := os.Getenv(envClustarrLibraryDSN)
	if dsn == "" {
		log.Warn("no library store address; MediaFiles and Episodes are read from the apiserver, which a current clustarr no longer serves them from", "env", envClustarrLibraryDSN)
		return nil, func() {}
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Error("clustarr's library store address does not parse; MediaFiles and Episodes are not read", "err", err)
		return nil, func() {}
	}
	kinds := map[schema.GroupVersionResource]*clustarrlib.Source{
		clustarrwatch.MediaFiles: {Pool: pool, Kind: "MediaFile", Table: "mediafile", Namespace: m.Config.Clustarr.Namespace},
		clustarrwatch.Episodes:   {Pool: pool, Kind: "Episode", Table: "episode", Namespace: m.Config.Clustarr.Namespace},
	}
	return func(gvr schema.GroupVersionResource) *clustarrlib.Source { return kinds[gvr] }, pool.Close
}

func (m *Manager) watchClustarr(ctx context.Context) {
	// A pushed library reads nothing of clustarr's: no library store is
	// opened and the watcher starts no informer (the 2026-12-02
	// pushed-library design).
	pushed := m.Config.Clustarr.Pushed()
	var library func(schema.GroupVersionResource) *clustarrlib.Source
	if !pushed {
		var closeLibrary func()
		library, closeLibrary = m.clustarrLibrary(ctx)
		defer closeLibrary()
	}
	w := &clustarrwatch.Watcher{
		Dynamic:       m.Dynamic,
		Library:       library,
		Pushed:        pushed,
		Namespace:     m.Config.Clustarr.Namespace,
		Mapper:        clustarrwatch.NewMapper(m.Config.Clustarr.PathMappings),
		PMS:           m.pms(),
		ItemID:        m.plexItemID,
		RefreshAtOnce: m.Config.Clustarr.RefreshesAtOnce(),
		MovieProvider: m.provision().ProviderFor("movie"),
		TVProvider:    m.provision().ProviderFor("show"),
		Logger:        logging.SubsystemLogger(m.Logger, "clustarr.watch"),
		Counters: clustarrwatch.Counters{
			Scans:      func(scope string) { m.Metrics.ClustarrScans.WithLabelValues(scope).Inc() },
			Refreshes:  m.Metrics.ClustarrRefreshes.Inc,
			Unmappable: m.Metrics.ClustarrUnmappable.Inc,
			Uncovered:  m.Metrics.ClustarrUncovered.Inc,
			Synced: func(ok bool) {
				v := 0.0
				if ok {
					v = 1
				}
				m.Metrics.ClustarrWatchSynced.Set(v)
			},
		},
	}
	if m.pool != nil {
		// Plex's rows for the provisioned sections are a projection of
		// clustarr's MediaFiles (spec 2026-10-15, ADR 0008): the streams
		// and markers ADR 0006 seeded, and now the items, folders, parts
		// and media rows with them, written by the projection; Plex's
		// scanner never runs for those sections.
		// By title, a former one included: a file seeds before the
		// provisioner's rename as after it.
		seeder := &plexseed.Seeder{DB: m.pool, Libraries: m.provision().LibraryTitles()}
		// Files is the library as this pod mounts it, where Plex reads it:
		// the sweep takes a file Plex scanned that is gone off its item.
		w.Projection = &plexproject.Projector{
			DB: m.pool, Seeder: seeder, Refresh: w, Logger: logging.SubsystemLogger(m.Logger, "projection"),
			Files: &plexproject.DiskFiles{},
		}
		if len(m.provision().LibraryNames()) > 0 {
			// Provisioning reports the sections it owns. Until it has,
			// a change in a clustarr library waits rather than reaching
			// Plex; with no libraries to provision there is nothing to
			// wait for, and every section is Plex's.
			w.Sections = m.provisionedSections
		}
		w.Counters.Seeded = func() { m.Metrics.SeedFiles.WithLabelValues("seeded").Inc() }
		w.Counters.SeedUnmatched = func() { m.Metrics.SeedFiles.WithLabelValues("unmatched").Inc() }
		w.Counters.SeedErrors = func() { m.Metrics.SeedFiles.WithLabelValues("error").Inc() }
		w.Counters.Missing = func(action string, n int) {
			m.Metrics.ProjectionMissingFiles.WithLabelValues(action).Add(float64(n))
		}
	}
	m.mu.Lock()
	m.watcher = w
	m.mu.Unlock()
	if err := w.Run(ctx); err != nil && ctx.Err() == nil {
		m.Logger.Error("clustarr watch stopped", "err", err)
	}
}

// plexItemID finds the Plex item clustarr's provider matched, by the guid
// Plex stored. Read-only: the API has no documented filter by guid. A
// trashed row is no item to refresh, and a movie's edition is keyed
// <guid>/edition/<title> (plexproject.EditionGUID) while clustarr's movie
// names no edition: the edition is its file's.
func (m *Manager) plexItemID(ctx context.Context, guid string) (int64, bool, error) {
	if m.pool == nil {
		return 0, false, nil
	}
	var id int64
	err := m.pool.QueryRow(ctx, "SELECT id FROM metadata_items WHERE guid = $1 AND deleted_at IS NULL ORDER BY id LIMIT 1", guid).Scan(&id)
	if errors.Is(err, plexdb.ErrNoRows) && strings.Contains(guid, "://movie/") {
		err = m.pool.QueryRow(ctx, `SELECT id FROM metadata_items WHERE metadata_type = $2 AND deleted_at IS NULL
			AND split_part(guid::text, '/edition/', 1) = $1 ORDER BY id LIMIT 1`, guid, int(plexproject.TypeMovie)).Scan(&id)
	}
	if errors.Is(err, plexdb.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}
