package clustarrwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"

	"github.com/mediactl/clusterplex/pkg/clustarrlib"
	"github.com/mediactl/clusterplex/pkg/clustarrobj"
	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
	"github.com/mediactl/clusterplex/pkg/plexseed"
)

// errNoLogger is what a type nobody handed a Logger answers where its work
// starts (the 2026-11-10 structured-logging design §5): it invents none.
var errNoLogger = errors.New("clustarrwatch: Logger is required")

// Counters are the watcher's metrics, injected so this package does not
// register any.
type Counters struct {
	Scans      func(scope string)
	Refreshes  func()
	Unmappable func()
	Uncovered  func()
	// Synced reports whether the informers have synced; false once they
	// have not within SyncTimeout.
	Synced func(ok bool)
	// Seeded, SeedUnmatched and SeedErrors count Seed's outcomes: a file
	// written into Plex, one Plex has no part for yet, and a failure.
	Seeded        func()
	SeedUnmatched func()
	SeedErrors    func()
	// Missing counts what the projection's sweeps did with files that are
	// gone, by action: removed (a row Plex's scanner made, taken off its
	// item), revived (one whose file came back) and projected (a row the
	// projection wrote whose MediaFile names a file that is not there).
	Missing func(action string, n int)
}

// Watcher follows one clustarr namespace and tells one Plex what changed.
type Watcher struct {
	Dynamic   dynamic.Interface
	Namespace string
	Mapper    Mapper
	PMS       *plexapi.Client
	// ItemID finds the Plex item matched to a clustarr guid.
	ItemID func(ctx context.Context, guid string) (int64, bool, error)
	// MovieProvider and TVProvider are the provider identifiers whose
	// guids Plex stores; "" skips refreshes of that kind.
	MovieProvider string
	TVProvider    string
	Counters      Counters
	Logger        *slog.Logger

	// For tests; zero values take the spec's timings.
	ScanDelay, RefreshDelay, FlushEvery, SectionTTL time.Duration
	// RefreshAtOnce is how many refreshes Plex is asked for at a time
	// (Scheduler.RefreshAtOnce): positive paces them behind Plex's own
	// "Updating Metadata" activity; zero sends every one as it falls due.
	RefreshAtOnce int
	// MissRefetch is how old the library list must be before a path no
	// library covers makes the watcher list them again; zero is 30s.
	MissRefetch time.Duration
	// SyncTimeout is how long the informers may take to sync before the
	// watcher reports it; zero is 2m.
	SyncTimeout time.Duration
	// ServedEvery is how often the watcher asks the apiserver whether each
	// custom resource it follows is still served, and asks again for one
	// that is not; zero is 30s.
	ServedEvery time.Duration

	// Library answers the library store's source of a kind clustarr keeps
	// in Postgres (MediaFile, Episode; clustarr ADR-0024), nil for a kind
	// that is still a custom resource. With Library nil every kind is read
	// from the apiserver, as against a clustarr older than that.
	Library func(schema.GroupVersionResource) *clustarrlib.Source

	// Seed writes a file's probe and markers into Plex's library
	// (pkg/plexseed, ADR 0006); nil seeds nothing. Every file is seeded
	// once after the informers sync and every SeedResync (6h), and a file
	// whose probe or markers change is seeded again.
	Seed       func(ctx context.Context, plexPath string, in plexseed.Input) error
	SeedResync time.Duration
	// RatingsResync is how often the ratings Plex sorts by are written
	// onto the provisioned sections' movies and shows again (default 10m):
	// Plex erases an item's at each metadata refresh (resyncRatings).
	RatingsResync time.Duration
	// SeedBatch is how many files one flush seeds (default 50).
	SeedBatch int
	// SeedRetry is the backoff for a file Plex has no part for yet or
	// whose Seed failed (default 1m, 5m, 30m); after its last step the
	// resync takes over.
	SeedRetry []time.Duration
	// SeedTimeout bounds one Seed (default 30s): seeding runs on the
	// tick that places scans and refreshes.
	SeedTimeout time.Duration

	// Pushed is a library its owner posts (the 2026-12-02 pushed-library
	// design, plex.clustarr.source: push): no informer is started and no
	// clustarr resource is read; the manager's library routes call
	// ApplyPushed, RemovePushed, TellItems and SyncPushed. Unset, the
	// watcher reads clustarr itself and refuses those calls.
	Pushed bool

	// Projection, when set, owns the sections Sections names (spec
	// 2026-10-15): their MediaFile changes are applied to Plex's rows in
	// place of Seed and of the folder refreshes, a deleted file is
	// removed, and the resync reconciles each section whole. Sections
	// maps a provisioned section's Plex key to its database ids; a key not
	// in it is not provisioned and keeps the folder-refresh path.
	Projection Projection
	Sections   func() map[string]SectionIDs
	// SweepDelay is how long after Plex finished refreshing an item its
	// sweep waits, so a burst of refreshes sweeps each item once (default
	// 10s). The watcher follows Plex's notification stream for them.
	SweepDelay time.Duration

	sched *Scheduler
	ctx   context.Context
	// files is the MediaFile informer's store, the reconcile's want list.
	files cache.Store

	projMu       sync.Mutex
	removals     map[string]removal
	sectionLocks map[string]*sync.Mutex
	// sweeps are the items Plex refreshed, by section key and item id,
	// each due at its time.
	sweeps map[sweepKey]time.Time
	// synced is set once the informers have synced: a reconcile before
	// that would read an empty library (review C4). hadSections records
	// the sections becoming known, which releases the files that waited.
	synced atomic.Bool
	// unserved holds the custom resources the apiserver does not serve (its
	// CRD deleted, as when clustarr moves a kind into its library store):
	// while any is held the watch reads as not synced, so nothing is
	// projected or deleted from a cache that may be empty because the
	// resource is gone, not because the library is.
	unserved    sync.Map
	apiGVRs     []schema.GroupVersionResource
	hadSections bool
	// syncWanted is set when only the pusher can answer what was asked (a
	// scan of a provisioned library) and cleared by its next sync.
	syncWanted atomic.Bool

	mu         sync.Mutex
	sections   []plexapi.Section
	sectionsAt time.Time
	// pending holds mapped paths that could not be placed because Plex did
	// not answer; each flush tries them again. held holds the paths in a
	// section on clustarr's providers that changed before provisioning
	// reported its sections; they are placed once it has.
	pending []string
	held    map[string]bool

	seedMu    sync.Mutex
	seedQueue map[string]*clustarrobj.Object
	seedOrder []string
	// seedRetry holds files waiting out a backoff step; seedAttempts, the
	// steps a queued file has taken. A change to the file starts it over.
	seedRetry    map[string]seedRetry
	seedAttempts map[string]int
	// items are the Movie, Series and Episode caches a seed reads its
	// item's original language from; set before the informers start.
	items map[schema.GroupVersionResource]cache.Indexer
}

type seedRetry struct {
	u        *clustarrobj.Object
	at       time.Time
	attempts int
}

// library is the library store's source of a kind clustarr keeps there, or
// nil for a kind that is a custom resource (and for every kind when the
// watcher has no Library).
func (w *Watcher) library(gvr schema.GroupVersionResource) *clustarrlib.Source {
	if w.Library == nil {
		return nil
	}
	return w.Library(gvr)
}

// Run watches until ctx is done.
func (w *Watcher) Run(ctx context.Context) error {
	if w.Logger == nil {
		return errNoLogger
	}
	w.ctx = ctx
	w.sched = &Scheduler{
		Scan: w.scan, Refresh: w.refresh, RefreshID: w.refreshID,
		ScanDelay: w.ScanDelay, RefreshDelay: w.RefreshDelay, Logger: w.Logger,
		RefreshAtOnce: w.RefreshAtOnce, RefreshBusy: w.plexRefreshing,
	}
	if w.Pushed {
		return w.runPushed(ctx)
	}
	// One kind at a time: the next kind is listed once this one is in its
	// cache. The caches cost the same in the end, and a WatchList (client-go
	// 0.37 against a 1.37 apiserver) trims each object as it streams, but a
	// list the reflector falls back to -- a WatchList the apiserver refuses,
	// as it does until its cache is ready after a restart -- decodes the
	// whole collection before trimming it: four at once peaked at 2.3 GB on
	// talos (2026-11-03), one at a time the largest alone.
	add := func(gvr schema.GroupVersionResource, hs ...cache.ResourceEventHandler) (cache.SharedIndexInformer, error) {
		// A kind clustarr keeps in its library store (its ADR-0024) is read
		// from there; the apiserver no longer serves it.
		var (
			inf   cache.SharedIndexInformer
			start func()
		)
		if lw := w.library(gvr); lw != nil {
			inf = lw.Informer()
			start = func() { go inf.Run(ctx.Done()) }
		} else {
			f := dynamicinformer.NewFilteredDynamicSharedInformerFactory(w.Dynamic, 0, w.Namespace, nil)
			inf = f.ForResource(gvr).Informer()
			start = func() { f.Start(ctx.Done()) }
		}
		if err := inf.SetTransform(clustarrobj.Transform); err != nil {
			return nil, err
		}
		if gvr != MediaFiles {
			// The items recording one Plex id are found by it (plexIDShared).
			if err := inf.AddIndexers(cache.Indexers{plexIDIndex: clustarrobj.PlexIDIndex}); err != nil {
				return nil, err
			}
		}
		for _, h := range hs {
			if _, err := inf.AddEventHandler(h); err != nil {
				return nil, err
			}
		}
		if lw := w.library(gvr); lw == nil {
			if !w.awaitServed(ctx, gvr) {
				return nil, ctx.Err()
			}
			w.apiGVRs = append(w.apiGVRs, gvr)
		}
		start()
		if !w.waitForSync(ctx, gvr.Resource, inf.HasSynced) {
			return nil, ctx.Err()
		}
		return inf, nil
	}
	fileHandlers := []cache.ResourceEventHandler{w.fileHandler()}
	if w.Seed != nil || w.Projection != nil {
		fileHandlers = append(fileHandlers, w.seedHandler())
	}
	files, err := add(MediaFiles, fileHandlers...)
	if err != nil {
		return err
	}
	w.files = files.GetStore()
	for _, it := range []struct {
		gvr      schema.GroupVersionResource
		plexType string
		provider string
	}{
		{Movies, "movie", w.MovieProvider},
		{Series, "show", w.TVProvider},
		{Episodes, "episode", w.TVProvider},
	} {
		var hs []cache.ResourceEventHandler
		if it.provider != "" {
			hs = append(hs, w.itemHandler(it.plexType, it.provider))
		}
		if len(hs) == 0 && w.Seed == nil && w.Projection == nil {
			continue
		}
		inf, err := add(it.gvr, hs...)
		if err != nil {
			return err
		}
		if w.items == nil {
			w.items = map[schema.GroupVersionResource]cache.Indexer{}
		}
		w.items[it.gvr] = inf.GetIndexer()
	}
	w.Logger.Info("the clustarr watch has synced", "namespace", w.Namespace)
	report(w.Counters.Synced, true)
	w.synced.Store(true)
	go w.watchServed(ctx)
	if w.Projection != nil && w.PMS != nil {
		go w.followRefreshes(ctx)
	}
	caughtUp := false
	var nextResync time.Time // zero: seed everything on the first tick
	resync := w.SeedResync
	if resync <= 0 {
		resync = 6 * time.Hour
	}
	var nextRatings time.Time // zero: the first tick
	ratingsEvery := w.RatingsResync
	if ratingsEvery <= 0 {
		ratingsEvery = 10 * time.Minute
	}

	every := w.FlushEvery
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if !caughtUp {
				caughtUp = w.catchUp(ctx) == nil
			}
			w.retryPending()
			w.sched.Flush(ctx)
			switch {
			case w.Projection != nil:
				// A resource the apiserver does not serve holds every pass:
				// its cache may be empty because the resource is gone.
				ready := w.synced.Load()
				if now := time.Now(); ready && !now.Before(nextResync) && w.resyncProjection(ctx) {
					nextResync = now.Add(resync)
				}
				if now := time.Now(); ready && !now.Before(nextRatings) && w.resyncRatings(ctx) {
					nextRatings = now.Add(ratingsEvery)
				}
				if !w.hadSections && !w.sectionsUnknown() {
					// The sections just became known: everything that
					// waited for them is tried now, not after its backoff.
					w.hadSections = true
					w.promoteSeedRetries(time.Now().Add(365 * 24 * time.Hour))
					w.releaseHeld()
				}
				w.promoteSeedRetries(time.Now())
				// Applies before removals: an upgrade's new file lands
				// before its old one goes, so the item never empties
				// between the two (review C2).
				w.flushSeeds(ctx)
				w.flushRemovals(ctx)
				w.flushSweeps(ctx)
			case w.Seed != nil:
				if now := time.Now(); !now.Before(nextResync) {
					for _, obj := range files.GetStore().List() {
						if o, ok := clustarrobj.AsObject(obj); ok {
							w.enqueueSeed(o)
						}
					}
					nextResync = now.Add(resync)
				}
				w.promoteSeedRetries(time.Now())
				w.flushSeeds(ctx)
			}
		}
	}
}

// isServed asks the apiserver for one object of a custom resource: false when
// it answers NotFound, which is a resource it does not serve and never an
// empty list. Any other error leaves the question open (true), since the
// informer reports those through waitForSync.
func (w *Watcher) isServed(ctx context.Context, gvr schema.GroupVersionResource) bool {
	_, err := w.Dynamic.Resource(gvr).Namespace(w.Namespace).List(ctx, metav1.ListOptions{Limit: 1})
	return !apierrors.IsNotFound(err)
}

func (w *Watcher) servedEvery() time.Duration {
	if w.ServedEvery > 0 {
		return w.ServedEvery
	}
	return 30 * time.Second
}

// awaitServed holds a custom resource's informer back until the apiserver
// serves it, logging at error once and reporting Synced(false); it checks
// again every ServedEvery. False means ctx ended.
func (w *Watcher) awaitServed(ctx context.Context, gvr schema.GroupVersionResource) bool {
	if w.isServed(ctx, gvr) {
		return true
	}
	w.Logger.Error("the apiserver does not serve a resource the clustarr watch follows; nothing is projected "+
		"or deleted until it does (clustarr keeps this kind in its library store, so run push mode, "+
		"plex.clustarr.source: push)", "resource", gvr.String(), "namespace", w.Namespace)
	report(w.Counters.Synced, false)
	t := time.NewTicker(w.servedEvery())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			if w.isServed(ctx, gvr) {
				w.Logger.Info("the apiserver serves the resource again", "resource", gvr.String())
				return true
			}
		}
	}
}

// watchServed follows the served resources after the first sync: while any
// goes unserved the watch reads as not synced (error logged once per
// outage), and when every one is back it reads as synced again; the
// informers relist on their own.
func (w *Watcher) watchServed(ctx context.Context) {
	t := time.NewTicker(w.servedEvery())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, gvr := range w.apiGVRs {
			_, was := w.unserved.Load(gvr)
			switch served := w.isServed(ctx, gvr); {
			case !served && !was:
				w.unserved.Store(gvr, true)
				w.synced.Store(false)
				w.Logger.Error("the apiserver no longer serves a resource the clustarr watch follows; "+
					"the library is held as it was until it does", "resource", gvr.String(), "namespace", w.Namespace)
				report(w.Counters.Synced, false)
			case served && was:
				w.unserved.Delete(gvr)
				w.Logger.Info("the apiserver serves the resource again", "resource", gvr.String())
			}
		}
		n := 0
		w.unserved.Range(func(any, any) bool { n++; return true })
		if n == 0 && !w.synced.Load() {
			w.synced.Store(true)
			report(w.Counters.Synced, true)
		}
	}
}

// waitForSync waits for a kind's informer, reporting through Counters.Synced
// and the log when it has not synced within SyncTimeout: clustarr's CRDs
// missing, the wrong namespace or no RBAC all look like this, and otherwise
// say nothing. It keeps waiting afterwards; false means ctx ended.
func (w *Watcher) waitForSync(ctx context.Context, resource string, synced cache.InformerSynced) bool {
	timeout := w.SyncTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	ok := cache.WaitForCacheSync(tctx.Done(), synced)
	cancel()
	if !ok {
		if ctx.Err() != nil {
			return false
		}
		w.Logger.Error("the clustarr watch has not synced; check that the catalog.clustarr.io CRDs exist "+
			"and that this pod may list them in the namespace", "namespace", w.Namespace, "resource", resource, "after", timeout)
		report(w.Counters.Synced, false)
		if !cache.WaitForCacheSync(ctx.Done(), synced) {
			return false
		}
	}
	return true
}

// catchUp covers what changed while no pod was watching: one non-forced
// refresh of each library on a clustarr agent, which Plex limits to
// folders whose modification time moved. A section the projection owns is
// left to its resync, and until provisioning has reported which those are
// catchUp waits, so Plex never walks one. It fails while Plex is not
// answering or the sections are unknown, and Run tries again at the next
// flush.
func (w *Watcher) catchUp(ctx context.Context) error {
	if w.sectionsUnknown() {
		return errNoSections
	}
	sections, err := w.sectionList(ctx, false)
	if err != nil {
		return err
	}
	for _, s := range sections {
		if s.Agent == "" || (s.Agent != w.MovieProvider && s.Agent != w.TVProvider) {
			continue
		}
		if w.projectsKey(s.Key) {
			continue // the projection's resync reconciles it instead; Plex never walks it
		}
		if err := w.PMS.RefreshSection(ctx, s.Key, "", false); err != nil {
			return err
		}
	}
	return nil
}

func (w *Watcher) fileHandler() cache.ResourceEventHandler {
	return cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj any, initial bool) {
			if initial {
				return // the baseline, not a change
			}
			if f, ok := fileOf(obj); ok {
				w.enqueueFile(f.Path)
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			of, ook := fileOf(oldObj)
			nf, nok := fileOf(newObj)
			if ook && nok && of == nf {
				return
			}
			// A transcode swapped in place: same folder, new bytes.
			if ook && nok && of.Path == nf.Path {
				w.enqueueFile(nf.Path)
				return
			}
			if ook {
				w.enqueueFile(of.Path)
			}
			if nok {
				w.enqueueFile(nf.Path)
			}
		},
		DeleteFunc: func(obj any) {
			if f, ok := fileOf(obj); ok {
				w.enqueueFile(f.Path)
			}
		},
	}
}

func (w *Watcher) itemHandler(plexType, provider string) cache.ResourceEventHandler {
	return cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj any, initial bool) {
			// An item arriving after its files: the files waited for it
			// (projectOne's errUnresolved), and now apply.
			if initial || w.Projection == nil {
				return
			}
			if n, ok := clustarrobj.AsObject(obj); ok {
				for _, f := range w.filesOfItem(plexType, n.Name) {
					w.enqueueSeed(f)
				}
				w.rekeySharers(nil, n)
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			o, ok1 := clustarrobj.AsObject(oldObj)
			n, ok2 := clustarrobj.AsObject(newObj)
			if !ok1 || !ok2 || (o.MetadataHash == n.MetadataHash && o.ChainKey == n.ChainKey) {
				return
			}
			w.rekeySharers(o, n)
			if w.Projection != nil && o.ChainKey != n.ChainKey {
				// The chain's guids changed -- the Plex id arriving, the
				// series' season ids -- so every file of the item is
				// applied again, which re-keys the rows (review C1).
				for _, f := range w.filesOfItem(plexType, n.Name) {
					w.enqueueSeed(f)
				}
			}
			w.sched.EnqueueRefresh(w.itemGUID(provider, plexType, n))
		},
		DeleteFunc: func(obj any) {
			if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = t.Obj
			}
			if o, ok := clustarrobj.AsObject(obj); ok {
				w.rekeySharers(o, nil)
			}
		},
	}
}

// fileOf reads the file a handler was given, a tombstone's included.
func fileOf(obj any) (clustarrobj.File, bool) {
	if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = t.Obj
	}
	o, ok := clustarrobj.AsObject(obj)
	if !ok {
		return clustarrobj.File{}, false
	}
	return o.File()
}

func (w *Watcher) enqueueFile(p string) {
	mapped, ok := w.Mapper.Map(p)
	if !ok {
		inc(w.Counters.Unmappable)
		return
	}
	w.enqueueMapped(mapped)
}

// enqueueMapped queues a scan of the folder of a path as Plex sees it. A
// Plex that does not answer keeps the path pending rather than dropping it.
func (w *Watcher) enqueueMapped(mapped string) {
	s, ok, err := w.sectionFor(mapped)
	switch {
	case err != nil:
		w.mu.Lock()
		w.pending = append(w.pending, mapped)
		w.mu.Unlock()
	case !ok:
		inc(w.Counters.Uncovered)
	case w.projectsKey(s.Key):
		// The projection applied the change itself; no scan.
	case w.sectionsUnknown() && w.providerSection(s):
		// Possibly the projection's: held until provisioning reports.
		w.mu.Lock()
		if w.held == nil {
			w.held = map[string]bool{}
		}
		w.held[mapped] = true
		w.mu.Unlock()
	default:
		w.sched.EnqueueScan(s.Key, path.Dir(mapped))
	}
}

func (w *Watcher) projectsKey(key string) bool {
	_, ok := w.provisioned(key)
	return ok
}

// releaseHeld places the paths held until provisioning reported: a scan
// for a section that turned out to be Plex's, nothing for the projection's.
func (w *Watcher) releaseHeld() {
	w.mu.Lock()
	held := w.held
	w.held = nil
	w.mu.Unlock()
	for p := range held {
		w.enqueueMapped(p)
	}
}

// retryPending places the paths Plex could not be asked about before.
func (w *Watcher) retryPending() {
	w.mu.Lock()
	pending := w.pending
	w.pending = nil
	w.mu.Unlock()
	for _, p := range pending {
		w.enqueueMapped(p)
	}
}

// sectionFor is the library with the longest location containing p. A
// path none covers lists the libraries again once the list is MissRefetch
// old, since the provisioner may have created one since.
func (w *Watcher) sectionFor(p string) (plexapi.Section, bool, error) {
	sections, err := w.sectionList(w.ctx, false)
	if err != nil {
		return plexapi.Section{}, false, err
	}
	if s, ok := longestCovering(sections, p); ok {
		return s, true, nil
	}
	refetch := w.MissRefetch
	if refetch <= 0 {
		refetch = 30 * time.Second
	}
	w.mu.Lock()
	stale := time.Since(w.sectionsAt) >= refetch
	w.mu.Unlock()
	if !stale {
		return plexapi.Section{}, false, nil
	}
	if sections, err = w.sectionList(w.ctx, true); err != nil {
		return plexapi.Section{}, false, err
	}
	s, ok := longestCovering(sections, p)
	return s, ok, nil
}

func longestCovering(sections []plexapi.Section, p string) (plexapi.Section, bool) {
	var best plexapi.Section
	bestLen := -1
	for _, s := range sections {
		for _, l := range s.Location {
			loc := path.Clean(l.Path)
			if (p == loc || strings.HasPrefix(p, loc+"/")) && len(loc) > bestLen {
				best, bestLen = s, len(loc)
			}
		}
	}
	return best, bestLen >= 0
}

// sectionList is Plex's libraries, cached for SectionTTL unless force.
// Plex is asked without holding the lock, so a slow answer does not stall
// another handler.
func (w *Watcher) sectionList(ctx context.Context, force bool) ([]plexapi.Section, error) {
	ttl := w.SectionTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	w.mu.Lock()
	if !force && w.sections != nil && time.Since(w.sectionsAt) < ttl {
		s := w.sections
		w.mu.Unlock()
		return s, nil
	}
	w.mu.Unlock()
	s, err := w.PMS.Sections(ctx)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.sections, w.sectionsAt = s, time.Now()
	w.mu.Unlock()
	return s, nil
}

func (w *Watcher) scan(ctx context.Context, section, folder string) error {
	if err := w.PMS.RefreshSection(ctx, section, folder, false); err != nil {
		return err
	}
	scope := "folder"
	if folder == "" {
		scope = "section"
	}
	if w.Counters.Scans != nil {
		w.Counters.Scans(scope)
	}
	return nil
}

// plexRefreshing reports whether Plex is refreshing an item's metadata now,
// whoever asked for it: the pace sends the next only once it is not.
func (w *Watcher) plexRefreshing(ctx context.Context) (bool, error) {
	if w.PMS == nil {
		return false, nil
	}
	acts, err := w.PMS.Activities(ctx)
	if err != nil {
		return false, err
	}
	for _, a := range acts {
		if a.Type == plexapi.ActivityItemMetadata {
			return true, nil
		}
	}
	return false, nil
}

func (w *Watcher) refresh(ctx context.Context, guid string) error {
	id, found, err := w.ItemID(ctx, guid)
	if err != nil {
		return fmt.Errorf("look up the Plex item: %w", err)
	}
	if !found {
		return nil // not matched yet; the scan of its file will match it
	}
	if err := w.PMS.RefreshItem(ctx, id); err != nil {
		return err
	}
	inc(w.Counters.Refreshes)
	return nil
}

// refreshID refreshes a Plex item by its id: a row the projection
// inserted, which Plex fills from the provider.
func (w *Watcher) refreshID(ctx context.Context, id int64) error {
	if err := w.PMS.RefreshItem(ctx, id); err != nil {
		return err
	}
	inc(w.Counters.Refreshes)
	return nil
}

func report(f func(bool), v bool) {
	if f != nil {
		f(v)
	}
}

func inc(f func()) {
	if f != nil {
		f()
	}
}

// seedHandler queues a file for Seed when what the seeder writes changed:
// its path, probe or markers. The initial list is left to the first
// resync, which seeds every file.
func (w *Watcher) seedHandler() cache.ResourceEventHandler {
	return cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj any, initial bool) {
			if o, ok := clustarrobj.AsObject(obj); ok && !initial {
				w.enqueueSeed(o)
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			o, ok1 := clustarrobj.AsObject(oldObj)
			n, ok2 := clustarrobj.AsObject(newObj)
			// A file's edition is its Plex item's (plexproject.Resolve), so
			// a corrected one is applied as a seed change is.
			if ok1 && ok2 && (o.SeedKey != n.SeedKey || o.Edition != n.Edition) {
				w.enqueueSeed(n)
			}
			// A file moved to another library leaves the one it was in
			// (enqueueDeparture; the flush tells a move between sections
			// from a rename inside one).
			if ok1 && ok2 && w.Projection != nil && o.Path != "" && n.Path != "" && o.Path != n.Path {
				w.enqueueDeparture(o, n)
			}
		},
		DeleteFunc: func(obj any) {
			if w.Projection == nil {
				return
			}
			if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = t.Obj
			}
			if o, ok := clustarrobj.AsObject(obj); ok {
				w.forgetSeed(o.Name) // a pending apply would resurrect it (review I13)
				w.enqueueRemoval(o)
			}
		},
	}
}

// forgetSeed drops a file from the queue and its retries.
func (w *Watcher) forgetSeed(name string) {
	w.seedMu.Lock()
	defer w.seedMu.Unlock()
	delete(w.seedRetry, name)
	delete(w.seedAttempts, name)
	if _, queued := w.seedQueue[name]; queued {
		delete(w.seedQueue, name)
		w.seedOrder = slices.DeleteFunc(w.seedOrder, func(n string) bool { return n == name })
	}
}

func (w *Watcher) enqueueSeed(o *clustarrobj.Object) {
	w.seedMu.Lock()
	defer w.seedMu.Unlock()
	delete(w.seedRetry, o.Name)
	delete(w.seedAttempts, o.Name)
	w.queueSeedLocked(o)
}

func (w *Watcher) queueSeedLocked(o *clustarrobj.Object) {
	if w.seedQueue == nil {
		w.seedQueue = map[string]*clustarrobj.Object{}
	}
	if _, queued := w.seedQueue[o.Name]; !queued {
		w.seedOrder = append(w.seedOrder, o.Name)
	}
	w.seedQueue[o.Name] = o
}

// promoteSeedRetries queues every file whose backoff step has passed.
func (w *Watcher) promoteSeedRetries(now time.Time) {
	w.seedMu.Lock()
	defer w.seedMu.Unlock()
	for name, r := range w.seedRetry {
		if now.Before(r.at) {
			continue
		}
		delete(w.seedRetry, name)
		if _, queued := w.seedQueue[name]; queued {
			continue // a change queued it meanwhile, and started it over
		}
		w.queueSeedLocked(r.u)
		if w.seedAttempts == nil {
			w.seedAttempts = map[string]int{}
		}
		w.seedAttempts[name] = r.attempts
	}
}

// retrySeed schedules u's next backoff step, or leaves it to the resync
// after the last.
func (w *Watcher) retrySeed(o *clustarrobj.Object, attempts int) {
	steps := w.SeedRetry
	if steps == nil {
		steps = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}
	}
	if attempts >= len(steps) {
		return
	}
	w.seedMu.Lock()
	defer w.seedMu.Unlock()
	if _, queued := w.seedQueue[o.Name]; queued {
		return // changed while it was seeding: the new version is already queued
	}
	if w.seedRetry == nil {
		w.seedRetry = map[string]seedRetry{}
	}
	w.seedRetry[o.Name] = seedRetry{u: o, at: time.Now().Add(steps[attempts]), attempts: attempts + 1}
}

// item is the cached clustarr object gvr names, if the watcher reads gvr.
func (w *Watcher) item(gvr schema.GroupVersionResource, namespace, name string) (*clustarrobj.Object, bool) {
	st := w.items[gvr]
	if st == nil {
		return nil, false
	}
	obj, ok, err := st.GetByKey(namespace + "/" + name)
	if err != nil || !ok {
		return nil, false
	}
	o, ok := clustarrobj.AsObject(obj)
	return o.WithoutSharedPlexIDs(w.PlexIDShared), ok
}

// flushSeeds seeds up to SeedBatch queued files. A file Plex has no part
// for, or one that fails, is tried again on SeedRetry's backoff.
func (w *Watcher) flushSeeds(ctx context.Context) {
	batch := w.SeedBatch
	if batch <= 0 {
		batch = 50
	}
	timeout := w.SeedTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	w.seedMu.Lock()
	n := min(batch, len(w.seedOrder))
	names := append([]string(nil), w.seedOrder[:n]...)
	w.seedOrder = w.seedOrder[n:]
	objs := make([]*clustarrobj.Object, 0, n)
	attempts := make([]int, 0, n)
	for _, name := range names {
		objs = append(objs, w.seedQueue[name])
		attempts = append(attempts, w.seedAttempts[name])
		delete(w.seedQueue, name)
		delete(w.seedAttempts, name)
	}
	w.seedMu.Unlock()

	for i, o := range objs {
		if w.Projection != nil {
			sctx, cancel := context.WithTimeout(ctx, timeout)
			err := w.projectOne(sctx, o)
			cancel()
			switch {
			case err == nil:
				inc(w.Counters.Seeded)
				continue
			case errors.Is(err, errUnresolved), errors.Is(err, errNoSections):
				inc(w.Counters.SeedUnmatched)
			default:
				inc(w.Counters.SeedErrors)
				w.Logger.Warn("projection: apply", "file", o.Name, "err", err)
			}
			if ctx.Err() == nil {
				w.retrySeed(o, attempts[i])
			}
			continue
		}
		in, ok := o.SeedInput()
		if !ok {
			continue
		}
		in.OriginalLanguage = clustarrobj.OriginalLanguageOf(o, w.item)
		mapped, ok := w.Mapper.Map(in.Path)
		if !ok {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, timeout)
		err := w.Seed(sctx, mapped, in)
		cancel()
		switch {
		case err == nil:
			inc(w.Counters.Seeded)
			continue
		case errors.Is(err, plexseed.ErrNotInPlex):
			inc(w.Counters.SeedUnmatched)
		default:
			inc(w.Counters.SeedErrors)
			w.Logger.Warn("seed Plex", "path", mapped, "err", err)
		}
		if ctx.Err() == nil {
			w.retrySeed(o, attempts[i])
		}
	}
}
