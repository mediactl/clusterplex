package clustarrwatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mediactl/clusterplex/pkg/clustarrobj"
	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
	"github.com/mediactl/clusterplex/pkg/plexproject"
)

// Projection is what the watcher needs of plexproject.Projector (spec
// 2026-10-15 §5): every MediaFile change of a provisioned section is
// applied to Plex's rows, a deleted one is removed, and a section is
// reconciled whole on the resync or on a scan request.
type Projection interface {
	Apply(ctx context.Context, section, location int64, c plexproject.Change) error
	Delete(ctx context.Context, section int64, uid string) error
	Reconcile(ctx context.Context, section, location int64, folder string, want []plexproject.Change) (plexproject.Outcome, error)
	// Sweep takes the files that are gone off a section's items (or a
	// folder's, or one item's and those under it).
	Sweep(ctx context.Context, section int64, scope plexproject.SweepScope) (plexproject.SweepOutcome, error)
	// ReconcileRatings writes the ratings Plex sorts by onto a section's
	// movies and shows, by guid.
	ReconcileRatings(ctx context.Context, section int64, want map[string]plexproject.Rating) (int64, error)
	// ReconcilePosters has a section's movies and shows that Plex left on
	// their match result's thumb take the poster they have downloaded.
	ReconcilePosters(ctx context.Context, section int64) (int64, error)
	// The three a pushed library needs (push.go): a file's rows removed
	// but for those kept, the stamps a sync compares, and the ratings a
	// refresh erased put back from the badges Plex keeps.
	DeleteFile(ctx context.Context, section int64, fileUID string, keep []string) (int, error)
	Stamps(ctx context.Context, section int64) (map[string]string, error)
	FillRatingsFromBadges(ctx context.Context, section int64) (int64, error)
	// The three a dry run needs (push.go): what Apply, DeleteFile and
	// ReconcileRatings would do, each read-only.
	Plan(ctx context.Context, section, location int64, c plexproject.Change) (plexproject.ChangePlan, error)
	CountFile(ctx context.Context, section int64, fileUID string, keep []string) (int, error)
	PlanRatings(ctx context.Context, section int64, want map[string]plexproject.Rating, limit int) ([]plexproject.RatingChange, int, error)
}

// SectionIDs are a provisioned section's database ids: library_sections.id
// (Plex's section key), its first section_locations.id, and every location
// with its root, for a library with more than one folder (review I10).
type SectionIDs struct {
	Section, Location int64
	Locations         []SectionLocation
}

// SectionLocation is one section_locations row.
type SectionLocation struct {
	ID   int64
	Root string
}

// locationFor is the location id a mapped path falls under: the longest
// root that prefixes it, else the first.
func (s SectionIDs) locationFor(mapped string) int64 {
	best, id := -1, s.Location
	for _, l := range s.Locations {
		if (mapped == l.Root || strings.HasPrefix(mapped, l.Root+"/")) && len(l.Root) > best {
			best, id = len(l.Root), l.ID
		}
	}
	return id
}

// removal is a MediaFile's rows waiting to be taken off a section at the
// next flush: the stamps of every row it has, one per episode a
// multi-episode file holds, and the path that names the section -- a
// deleted file's own, or the one a moved file left. movedTo is where a
// moved file is now: its rows go only when that is another section, since
// inside one the apply re-points the row it has.
type removal struct {
	uids    []string
	path    string
	movedTo string
}

// provisioned is the section's ids when the projection owns it.
func (w *Watcher) provisioned(key string) (SectionIDs, bool) {
	if w.Projection == nil || w.Sections == nil {
		return SectionIDs{}, false
	}
	ids, ok := w.Sections()[key]
	return ids, ok
}

// sectionLock serialises everything the projection does to one section:
// the flush's applies and removals, a scan's reconcile and the resync's,
// so a reconcile never interleaves with the apply stream (spec §9).
func (w *Watcher) sectionLock(key string) *sync.Mutex {
	w.projMu.Lock()
	defer w.projMu.Unlock()
	if w.sectionLocks == nil {
		w.sectionLocks = map[string]*sync.Mutex{}
	}
	if w.sectionLocks[key] == nil {
		w.sectionLocks[key] = &sync.Mutex{}
	}
	return w.sectionLocks[key]
}

// enqueueRemoval queues a deleted MediaFile's removal.
func (w *Watcher) enqueueRemoval(o *clustarrobj.Object) {
	w.projMu.Lock()
	defer w.projMu.Unlock()
	if w.removals == nil {
		w.removals = map[string]removal{}
	}
	w.removals[o.Name] = removal{uids: plexproject.CoveredUIDs(string(o.UID), o.MediaName, o.MediaKeys), path: o.Path}
}

// enqueueDeparture queues the rows a MediaFile had at the path it left, was,
// for removal when it is now under another section's location: clustarr
// moved it to another library -- a Series stored under the anime root
// folder is in the Anime library, and its files follow it there (clustarr's
// anime library design, 2026-11-25) -- and its apply finds a file's row in
// the section its path is under alone, so nothing else takes the old one
// off before the section's next whole reconcile, and until then the show
// stands in both libraries with the one it left unavailable.
func (w *Watcher) enqueueDeparture(was, now *clustarrobj.Object) {
	w.projMu.Lock()
	defer w.projMu.Unlock()
	if w.removals == nil {
		w.removals = map[string]removal{}
	}
	w.removals[was.Name] = removal{
		uids: plexproject.CoveredUIDs(string(was.UID), was.MediaName, was.MediaKeys), path: was.Path, movedTo: now.Path,
	}
}

// flushRemovals removes every queued deletion from its section.
func (w *Watcher) flushRemovals(ctx context.Context) {
	w.projMu.Lock()
	batch := w.removals
	w.removals = nil
	w.projMu.Unlock()
	for name, r := range batch {
		mapped, ok := w.Mapper.Map(r.path)
		if !ok {
			continue
		}
		s, ok, err := w.sectionFor(mapped)
		if err != nil || !ok {
			continue
		}
		if r.movedTo != "" {
			// A file moved inside the section keeps its row.
			if to, ok := w.Mapper.Map(r.movedTo); ok {
				if t, ok, err := w.sectionFor(to); err != nil || (ok && t.Key == s.Key) {
					continue
				}
			}
		}
		ids, ok := w.provisioned(s.Key)
		if !ok {
			continue
		}
		lock := w.sectionLock(s.Key)
		lock.Lock()
		for _, uid := range r.uids {
			if err := w.Projection.Delete(ctx, ids.Section, uid); err != nil {
				inc(w.Counters.SeedErrors)
				w.Logger.Warn("projection: remove", "file", name, "row", uid, "err", err)
			}
		}
		lock.Unlock()
	}
}

// errUnresolved is a file whose item is not cached yet; it waits on the
// seed backoff, and the resync keeps its row meanwhile. errNoSections is
// a projection whose sections are not known yet (provisioning has not
// reported them): the file waits the same way (review I2).
var (
	errUnresolved = errors.New("the file's item is not cached yet")
	errNoSections = errors.New("the provisioned sections are not known yet")
	// ErrNotSynced is a reconcile asked for before the informers synced:
	// it would read an empty library (review C4).
	ErrNotSynced = errors.New("the clustarr watch has not synced; a reconcile now would read an empty library")
)

// projectOne applies one MediaFile to its section's rows.
func (w *Watcher) projectOne(ctx context.Context, o *clustarrobj.Object) error {
	mapped, ok := w.Mapper.Map(o.Path)
	if !ok {
		inc(w.Counters.Unmappable)
		return nil
	}
	s, ok, err := w.sectionFor(mapped)
	if err != nil {
		return err
	}
	if !ok {
		inc(w.Counters.Uncovered)
		return nil
	}
	ids, ok := w.provisioned(s.Key)
	if !ok {
		if w.sectionsUnknown() {
			return errNoSections
		}
		return nil // not the projection's: the folder-refresh path has it
	}
	changes, ok := w.changesOf(o, mapped)
	if len(changes) == 0 {
		return errUnresolved
	}
	lock := w.sectionLock(s.Key)
	lock.Lock()
	defer lock.Unlock()
	// Every episode a file holds that is resolved is applied; one that is
	// not yet makes the file wait and come back, when the applied ones
	// are current and write nothing.
	var errs []error
	for _, c := range changes {
		if c.Unresolved {
			continue
		}
		c.Location = ids.locationFor(mapped)
		if err := w.Projection.Apply(ctx, ids.Section, c.Location, c); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if !ok {
		return errUnresolved
	}
	return nil
}

// sectionsUnknown reports a projection waiting for provisioning's first
// report: Sections answers nil until provisioning has said which sections
// are the projection's, and an empty map once it has said none are. With no
// Sections at all (no libraries to provision) nothing is waited for.
func (w *Watcher) sectionsUnknown() bool {
	return w.Projection != nil && w.Sections != nil && w.Sections() == nil
}

// providerSection reports a section on one of clustarr's providers: until
// provisioning has reported, such a section may be the projection's, so
// Plex is not asked to walk it meanwhile (review I2). Once it has, only the
// sections it reported are the projection's; any other is Plex's, as
// ADR-0008 leaves it.
func (w *Watcher) providerSection(s plexapi.Section) bool {
	return s.Agent != "" && (s.Agent == w.MovieProvider || s.Agent == w.TVProvider)
}

// changesOf builds the projection's input for a MediaFile at its mapped
// path: one Change per item it is on, the item its mediaRef names first,
// then each other episode a multi-episode file holds. A Change whose item
// is not in the caches yet is Unresolved, and ok is false while any is.
// A file without a path yields none.
func (w *Watcher) changesOf(o *clustarrobj.Object, mapped string) ([]plexproject.Change, bool) {
	in, ok := o.SeedInput()
	if !ok {
		return nil, false
	}
	in.Path = mapped
	uid, key := string(o.UID), o.SeedKey
	all := true
	var out []plexproject.Change
	for _, cv := range plexproject.ResolveCovered(o, w.item) {
		c := plexproject.Change{UID: cv.UID(uid), PlexPath: mapped, SeedKey: key, Unresolved: !cv.OK}
		if cv.OK {
			c.Item = cv.Item
			c.Input = in
			c.Input.OriginalLanguage = cv.Item.OriginalLanguage
		}
		all = all && cv.OK
		out = append(out, c)
	}
	return out, all
}

// ReconcileSection is spec §8 for the provisioned section with Plex key
// key, or for folder under it, on the section's lock so it never overlaps
// the apply stream; ok is false when key is not a provisioned section.
func (w *Watcher) ReconcileSection(ctx context.Context, key, folder string) (plexproject.Outcome, bool, error) {
	ids, ok := w.provisioned(key)
	if !ok {
		return plexproject.Outcome{}, false, nil
	}
	if !w.synced.Load() {
		return plexproject.Outcome{}, true, ErrNotSynced
	}
	lock := w.sectionLock(key)
	lock.Lock()
	defer lock.Unlock()
	if w.Pushed {
		// What the library holds is the pusher's to say: the files gone
		// from disk are swept now, and the pusher is asked for a sync in
		// the answer to its next call.
		w.sweep(ctx, key, ids.Section, plexproject.SweepScope{Folder: folder})
		w.syncWanted.Store(true)
		return plexproject.Outcome{}, true, nil
	}
	want, err := w.changesUnder(ctx, key)
	if err != nil {
		return plexproject.Outcome{}, true, err
	}
	out, err := w.Projection.Reconcile(ctx, ids.Section, ids.Location, folder, want)
	if err != nil {
		return out, true, fmt.Errorf("reconcile section %s: %w", key, err)
	}
	w.Logger.Info("projection: reconciled", "section", key, "folder", folder,
		"applied", out.Applied, "deleted", out.Deleted, "adopted", out.Adopted, "unknown", out.Unknown, "failed", out.Failed)
	// Then the files that are gone, as Plex's own scanner took them off
	// before the projection replaced it. A sweep that fails is logged: the
	// rows are as the reconcile left them, and the next one tries again.
	w.sweep(ctx, key, ids.Section, plexproject.SweepScope{Folder: folder})
	return out, true, nil
}

// sweep runs the projection's sweep of a provisioned section, reporting
// what it did; the caller holds the section's lock.
func (w *Watcher) sweep(ctx context.Context, key string, section int64, scope plexproject.SweepScope) {
	out, err := w.Projection.Sweep(ctx, section, scope)
	if err != nil {
		w.Logger.Warn("projection: sweep", "section", key, "folder", scope.Folder, "item", scope.Item, "err", err)
	}
	if w.Counters.Missing != nil {
		w.Counters.Missing("removed", out.Removed)
		w.Counters.Missing("revived", out.Revived)
		w.Counters.Missing("projected", len(out.ProjectedMissing))
	}
	if out.Removed > 0 || out.Revived > 0 || len(out.ProjectedMissing) > 0 {
		w.Logger.Info("projection: swept gone files", "section", key, "folder", scope.Folder, "item", scope.Item,
			"checked", out.Checked, "removed", out.Removed, "revived", out.Revived, "skipped", out.Skipped,
			"clustarrNamesGoneFiles", len(out.ProjectedMissing), "firstGone", first(out.ProjectedMissing, 5))
	}
}

func first(s []string, n int) []string {
	return s[:min(n, len(s))]
}

// changesUnder lists the cached MediaFiles whose mapped path the section
// covers, as Changes -- the whole section even for a folder reconcile,
// which limits only what it applies (review I8); a file whose item is not
// cached is Unresolved, which the reconcile reads as wanted but not
// applied.
func (w *Watcher) changesUnder(ctx context.Context, key string) ([]plexproject.Change, error) {
	if w.files == nil {
		return nil, errors.New("the MediaFile informer is not running")
	}
	sections, err := w.sectionList(ctx, false)
	if err != nil {
		return nil, err
	}
	var out []plexproject.Change
	for _, obj := range w.files.List() {
		o, ok := clustarrobj.AsObject(obj)
		if !ok {
			continue
		}
		mapped, ok := w.Mapper.Map(o.Path)
		if !ok {
			continue
		}
		s, ok := longestCovering(sections, mapped)
		if !ok || s.Key != key {
			continue
		}
		changes, _ := w.changesOf(o, mapped)
		if len(changes) == 0 {
			changes = []plexproject.Change{{UID: string(o.UID), PlexPath: mapped, SeedKey: o.SeedKey, Unresolved: true}}
		}
		for _, c := range changes {
			if ids, ok := w.provisioned(key); ok {
				c.Location = ids.locationFor(mapped)
			}
			out = append(out, c)
		}
	}
	return out, nil
}

// resyncProjection reconciles every provisioned section whole: the first
// tick after the informers sync, then every SeedResync. It reports whether
// there were sections to reconcile, so an empty set does not count as a
// resync done.
func (w *Watcher) resyncProjection(ctx context.Context) bool {
	if w.Sections == nil || len(w.Sections()) == 0 {
		return false
	}
	for key := range w.Sections() {
		if _, _, err := w.ReconcileSection(ctx, key, ""); err != nil {
			inc(w.Counters.SeedErrors)
			w.Logger.Warn("projection: resync", "section", key, "err", err)
		}
	}
	return true
}

// resyncRatings writes the ratings Plex sorts by onto every provisioned
// section's movies and shows, from the cached Movies and Series: the first
// tick after the informers sync, then every RatingsResync. PMS keeps none
// of a provider's on an item's row and erases what is there at each refresh
// of the item (plexproject.Rating), so this runs far more often than the
// whole-section reconcile; a pass that finds nothing changed writes
// nothing. Every section is given every item: a row is found by its guid,
// and a movie's guid names no show. It reports whether there were sections,
// so an empty set does not count as a pass done.
func (w *Watcher) resyncRatings(ctx context.Context) bool {
	if w.Sections == nil || len(w.Sections()) == 0 {
		return false
	}
	want := w.ratingsWanted()
	for key, ids := range w.Sections() {
		w.reconcileRatings(ctx, key, ids.Section, want)
	}
	w.resyncPosters(ctx)
	return true
}

// ratingsWanted is every cached Movie's and Series' ratings by the guids a
// row of it may carry (plexproject.AddRatings). Every section is given
// every item: a row is found by its guid, and a movie's guid names no show.
func (w *Watcher) ratingsWanted() map[string]plexproject.Rating {
	want := map[string]plexproject.Rating{}
	for _, it := range []struct {
		gvr      schema.GroupVersionResource
		t        plexproject.ItemType
		provider string
	}{
		{Movies, plexproject.TypeMovie, w.MovieProvider},
		{Series, plexproject.TypeShow, w.TVProvider},
	} {
		st := w.items[it.gvr]
		if st == nil || it.provider == "" {
			continue
		}
		for _, obj := range st.List() {
			if o, ok := clustarrobj.AsObject(obj); ok {
				plexproject.AddRatings(want, o.WithoutSharedPlexIDs(w.PlexIDShared), it.t, it.provider)
			}
		}
	}
	return want
}

// reconcileRatings writes one section's ratings, on the section's lock as
// everything the projection writes to one section is (sectionLock). One
// statement, which writes only the rows that differ.
func (w *Watcher) reconcileRatings(ctx context.Context, key string, section int64, want map[string]plexproject.Rating) {
	lock := w.sectionLock(key)
	lock.Lock()
	n, err := w.Projection.ReconcileRatings(ctx, section, want)
	lock.Unlock()
	if err != nil {
		inc(w.Counters.SeedErrors)
		w.Logger.Warn("projection: ratings", "section", key, "err", err)
		return
	}
	if n > 0 {
		w.Logger.Info("projection: ratings written", "section", key, "rows", n)
	}
}

// putBackAfterRefresh writes again what Plex's refresh of an item erased or
// left wrong in the sections with an item Plex has just finished with
// (flushSweeps), by section key: the ratings Plex sorts by, which PMS sets
// to NULL at every metadata refresh of an item, and the poster a row stuck
// on its match result's thumb has now downloaded. The same two statements
// as the pass (resyncRatings), run for those sections now: a refreshed
// item's ratings are back within the sweep's delay of the refresh, where
// they waited for the next pass, up to RatingsResync (owner, 2026-12-02:
// "push non metadata agent data to our Plex items on refresh").
func (w *Watcher) putBackAfterRefresh(ctx context.Context, sections map[string]int64) {
	if len(sections) == 0 {
		return
	}
	if w.Pushed {
		// No cache to read them from: Plex's own badges, which the refresh
		// has just stored, say what the erased columns held.
		w.fillRatings(ctx, sections)
	} else if w.synced.Load() {
		// Not while a resource is unserved: its cache may be empty.
		want := w.ratingsWanted()
		for key, section := range sections {
			w.reconcileRatings(ctx, key, section, want)
		}
	}
	for key, section := range sections {
		w.reconcilePosters(ctx, key, section)
	}
}

// resyncPosters has every provisioned section's rows that Plex left on
// their match result's thumb take the poster they have downloaded
// (plexproject.ReconcilePosters). It rides the ratings pass: a row is stuck
// from its match on and nothing Plex does later frees it, so the next pass
// after a match is when it is put right.
func (w *Watcher) resyncPosters(ctx context.Context) {
	for key, ids := range w.Sections() {
		w.reconcilePosters(ctx, key, ids.Section)
	}
}

// reconcilePosters runs one section's poster repair on the section's lock.
func (w *Watcher) reconcilePosters(ctx context.Context, key string, section int64) {
	lock := w.sectionLock(key)
	lock.Lock()
	n, err := w.Projection.ReconcilePosters(ctx, section)
	lock.Unlock()
	if err != nil {
		inc(w.Counters.SeedErrors)
		w.Logger.Warn("projection: posters", "section", key, "err", err)
		return
	}
	if n > 0 {
		w.Logger.Info("projection: rows on their match thumb given their downloaded poster", "section", key, "rows", n)
	}
}

// NeedsRefresh is plexproject.Refresher: a row the projection inserted is
// refreshed by its id once it is quiet, so Plex fills it from the provider.
func (w *Watcher) NeedsRefresh(id int64) {
	if w.sched != nil {
		w.sched.EnqueueRefreshID(id)
	}
}

// filesOfItem lists the cached MediaFiles an item's chain reads: a
// movie's or an episode's by mediaRef -- an episode's also by the keys of a
// multi-episode file that holds it -- a show's by the files' seriesRef.
func (w *Watcher) filesOfItem(plexType, name string) []*clustarrobj.Object {
	if w.files == nil {
		return nil
	}
	var out []*clustarrobj.Object
	for _, obj := range w.files.List() {
		o, ok := clustarrobj.AsObject(obj)
		if !ok {
			continue
		}
		var match bool
		if plexType == "show" {
			// A show's files are its episodes' files: the file names the
			// episode, the episode names the series.
			if ep, ok := w.item(Episodes, o.Namespace, o.MediaName); ok && strings.EqualFold(o.MediaKind, "episode") {
				match = ep.SeriesRef == name
			}
		} else {
			match = strings.EqualFold(o.MediaKind, plexType) && o.MediaName == name
			if !match && plexType == "episode" && strings.EqualFold(o.MediaKind, "episode") {
				match = slices.Contains(o.MediaKeys, name)
			}
		}
		if match {
			out = append(out, o)
		}
	}
	return out
}

// itemGUID is the guid Plex stores for an item today: its Plex id's form
// once clustarr knows it, the provider's custom form before -- an
// episode's Plex id only inside a season Plex knows too, as the projection
// keys it (plexproject.EpisodePlexID). A movie's edition is its file's,
// which the refresh's lookup matches past (the manager's plexItemID). A
// Plex id two items record keys neither (PlexIDShared).
func (w *Watcher) itemGUID(provider, plexType string, o *clustarrobj.Object) string {
	t := map[string]plexproject.ItemType{"movie": plexproject.TypeMovie, "show": plexproject.TypeShow, "episode": plexproject.TypeEpisode}[plexType]
	plexID := o.WithoutSharedPlexIDs(w.PlexIDShared).PlexID
	if t == plexproject.TypeEpisode {
		s, ok := w.item(Series, o.Namespace, o.SeriesRef)
		if !ok {
			plexID = ""
		} else {
			plexID = plexproject.EpisodePlexID(o, s)
		}
	}
	return plexproject.GUID(provider, t, string(o.UID), plexID)
}

// plexIDIndex names the item caches' index over the Plex ids their items
// record (clustarrobj.PlexIDIndex).
const plexIDIndex = "plexID"

// PlexIDShared reports whether id is recorded more than once among the
// Movies, Series -- their seasons included -- and Episodes the watcher
// reads: such an id names no item, and no row is keyed by it
// (clustarrobj.Object.WithoutSharedPlexIDs). It is false until the watch
// has synced: the first resync, which applies every file, runs after.
func (w *Watcher) PlexIDShared(id string) bool {
	if id == "" || !w.synced.Load() {
		return false
	}
	n := 0
	for _, o := range w.recording(id) {
		n += o.PlexIDClaims()[id]
	}
	return n > 1
}

// recording lists the cached items that record the Plex id.
func (w *Watcher) recording(id string) []*clustarrobj.Object {
	var out []*clustarrobj.Object
	for _, st := range w.items {
		objs, err := st.ByIndex(plexIDIndex, id)
		if err != nil {
			continue
		}
		for _, obj := range objs {
			if o, ok := clustarrobj.AsObject(obj); ok {
				out = append(out, o)
			}
		}
	}
	return out
}

// rekeySharers applies again the files of every other item that records a
// Plex id was or now records and the other of the two does not: an id
// that became shared, or stopped being, changes how those items' rows are
// keyed (plexproject's keys), and nothing of theirs changed to say so.
// was is nil for an item that arrived, now for one that is gone.
func (w *Watcher) rekeySharers(was, now *clustarrobj.Object) {
	if w.Projection == nil || !w.synced.Load() {
		return
	}
	before, after := was.PlexIDClaims(), now.PlexIDClaims()
	self := now
	if self == nil {
		self = was
	}
	seen := map[string]bool{}
	rekey := func(id string) {
		for _, o := range w.recording(id) {
			key := o.Kind + "/" + o.Namespace + "/" + o.Name
			if o.UID == self.UID || seen[key] {
				continue
			}
			seen[key] = true
			plexType, ok := map[string]string{"Movie": "movie", "Series": "show", "Episode": "episode"}[o.Kind]
			if !ok {
				continue
			}
			for _, f := range w.filesOfItem(plexType, o.Name) {
				w.enqueueSeed(f)
			}
		}
	}
	for id, n := range before {
		if after[id] != n {
			rekey(id)
		}
	}
	for id, n := range after {
		if before[id] != n {
			rekey(id)
		}
	}
}
