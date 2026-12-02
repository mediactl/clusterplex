package clustarrwatch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/mediactl/clusterplex/pkg/plexproject"
)

// A pushed library (the 2026-12-02 pushed-library design): with Pushed set
// the watcher starts no informer and reads nothing of clustarr's. Whoever
// owns the files posts them to the manager's library routes, which call
// the methods here; the sections, their locks, the pace of refreshes, the
// sweeps and the ratings pass are the watcher's as before.

// The errors a pushed call ends in, beside the projection's own.
var (
	// ErrNotPushed is a pushed call to a watcher that reads clustarr's
	// resources itself: two sources would write one row against each
	// other.
	ErrNotPushed = errors.New("this deployment reads clustarr's resources itself (plex.clustarr.source: watch); it takes no pushed library")
	// ErrNotRunning is a call before the watcher runs, or before
	// provisioning has reported which sections are the projection's.
	ErrNotRunning = errors.New("the library projection is not running yet")
	// ErrNoMapping is a path no path mapping covers, and ErrNoLibrary one
	// no provisioned library's location covers: nothing can be written for
	// the file until the configuration or the path changes.
	ErrNoMapping = errors.New("no path mapping covers the file's path")
	ErrNoLibrary = errors.New("no provisioned library covers the file's path")
	// ErrSyncRefused is a sync that would remove every stamped row, or more
	// than half of them, without force: what a pusher that has not read its
	// own library looks like.
	ErrSyncRefused = errors.New("the sync would remove too much of the library; refused without force")
)

// PushedFile says what applying a pushed file did.
type PushedFile struct {
	// Section is the key of the library the file is in.
	Section string `json:"section"`
	// Applied counts the items the file was applied to; Removed the rows of
	// the file taken away: a covered item it dropped, or its rows in a
	// library it left.
	Applied int `json:"applied"`
	Removed int `json:"removed"`
}

func (w *Watcher) pushReady() error {
	switch {
	case !w.Pushed:
		return ErrNotPushed
	case w.Projection == nil || !w.synced.Load() || w.sectionsUnknown():
		return ErrNotRunning
	}
	return nil
}

// ApplyPushed applies one pushed file. path is the pusher's own; build
// answers the file's changes for the path as Plex sees it, one per item it
// is on. Every change is applied on the section's lock, then the file's
// rows that are no longer its own are removed: a covered item it dropped,
// and its rows in any other provisioned section, which a file that moved
// between libraries leaves behind.
func (w *Watcher) ApplyPushed(ctx context.Context, id, path string, build func(mapped string) ([]plexproject.Change, error)) (PushedFile, error) {
	var out PushedFile
	if err := w.pushReady(); err != nil {
		return out, err
	}
	mapped, ok := w.Mapper.Map(path)
	if !ok {
		inc(w.Counters.Unmappable)
		return out, ErrNoMapping
	}
	s, ok, err := w.sectionFor(mapped)
	if err != nil {
		return out, fmt.Errorf("list Plex's libraries: %w", err)
	}
	if !ok {
		inc(w.Counters.Uncovered)
		return out, ErrNoLibrary
	}
	ids, ok := w.provisioned(s.Key)
	if !ok {
		return out, ErrNoLibrary
	}
	changes, err := build(mapped)
	if err != nil {
		return out, err
	}
	out.Section = s.Key
	keep := make([]string, 0, len(changes))
	err = func() error {
		lock := w.sectionLock(s.Key)
		lock.Lock()
		defer lock.Unlock()
		var errs []error
		for _, c := range changes {
			c.Location = ids.locationFor(mapped)
			keep = append(keep, c.UID)
			if err := w.Projection.Apply(ctx, ids.Section, c.Location, c); err != nil {
				errs = append(errs, err)
				continue
			}
			out.Applied++
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
		n, err := w.Projection.DeleteFile(ctx, ids.Section, id, keep)
		out.Removed += n
		return err
	}()
	if err != nil {
		inc(w.Counters.SeedErrors)
		return out, err
	}
	inc(w.Counters.Seeded)
	n, err := w.removeElsewhere(ctx, id, s.Key)
	out.Removed += n
	return out, err
}

// RemovePushed removes a deleted file's rows from every provisioned
// section, and reports how many.
func (w *Watcher) RemovePushed(ctx context.Context, id string) (int, error) {
	if err := w.pushReady(); err != nil {
		return 0, err
	}
	return w.removeElsewhere(ctx, id, "")
}

// removeElsewhere removes the file's rows from every provisioned section
// but the one keyed except.
func (w *Watcher) removeElsewhere(ctx context.Context, id, except string) (int, error) {
	removed := 0
	var errs []error
	for key, ids := range w.Sections() {
		if key == except {
			continue
		}
		lock := w.sectionLock(key)
		lock.Lock()
		n, err := w.Projection.DeleteFile(ctx, ids.Section, id, nil)
		lock.Unlock()
		removed += n
		if err != nil {
			errs = append(errs, fmt.Errorf("section %s: %w", key, err))
		}
	}
	return removed, errors.Join(errs...)
}

// PushedItem is what a pusher tells of one item apart from its files.
type PushedItem struct {
	// GUIDs are the guids a row of the item may carry.
	GUIDs []string
	// Rating is written under each guid when Rated is set.
	Rating plexproject.Rating
	Rated  bool
	// Refresh asks Plex to refresh the item.
	Refresh bool
}

// PushedItems says what telling items did.
type PushedItems struct {
	// RatingRows counts the rows whose ratings were written; Refreshes the
	// items Plex will be asked to refresh.
	RatingRows int64 `json:"ratingRows"`
	Refreshes  int   `json:"refreshes"`
}

// TellItems writes the ratings the items tell onto every provisioned
// section's rows of them, with the statement the ratings pass uses, and
// queues a refresh of each item that asks for one, by the row Plex holds
// it under, behind the same pace as every other refresh.
func (w *Watcher) TellItems(ctx context.Context, items []PushedItem) (PushedItems, error) {
	var out PushedItems
	if err := w.pushReady(); err != nil {
		return out, err
	}
	want := map[string]plexproject.Rating{}
	for _, it := range items {
		if !it.Rated {
			continue
		}
		for _, g := range it.GUIDs {
			// The first item to name a guid has it, as an item's own guid
			// has always come before another's prior one.
			if _, taken := want[g]; !taken {
				want[g] = it.Rating
			}
		}
	}
	var errs []error
	if len(want) > 0 {
		for key, ids := range w.Sections() {
			lock := w.sectionLock(key)
			lock.Lock()
			n, err := w.Projection.ReconcileRatings(ctx, ids.Section, want)
			lock.Unlock()
			out.RatingRows += n
			if err != nil {
				errs = append(errs, fmt.Errorf("ratings of section %s: %w", key, err))
			}
		}
	}
	for _, it := range items {
		if !it.Refresh || w.ItemID == nil || w.sched == nil {
			continue
		}
		for _, g := range it.GUIDs {
			id, found, err := w.ItemID(ctx, g)
			if err != nil {
				errs = append(errs, fmt.Errorf("look up %s: %w", g, err))
				break
			}
			if found {
				w.sched.EnqueueRefreshID(id)
				out.Refreshes++
				break
			}
		}
	}
	return out, errors.Join(errs...)
}

// SyncedFile is one file of a pusher's library: its id, the version of the
// document the pusher would post ("" for one it cannot describe yet), and
// the stamps of every row it has.
type SyncedFile struct {
	ID      string
	Version string
	UIDs    []string
}

// PushedSync says what a sync found and did.
type PushedSync struct {
	// Needed are the ids of the files the pusher is to post: no row, a row
	// missing for an item it is on, or a row at another version.
	Needed []string `json:"needed"`
	// Deleted counts the rows removed because no file names them; Current
	// the files that need nothing.
	Deleted int `json:"deleted"`
	Current int `json:"current"`
}

// SyncPushed compares a pusher's whole library with the stamps on the live
// rows of every provisioned section: a row no file names is removed, and
// the files whose rows are missing or at another version are answered as
// needed. A file with no version is one the pusher cannot describe yet: its
// rows are kept and it is never needed. A sync that names nothing while
// stamped rows exist, or would remove more than half of them, is refused
// unless force: it is what a pusher that has not read its library looks
// like.
func (w *Watcher) SyncPushed(ctx context.Context, files []SyncedFile, force bool) (PushedSync, error) {
	out := PushedSync{Needed: []string{}}
	if err := w.pushReady(); err != nil {
		return out, err
	}
	wanted := map[string]bool{}
	for _, f := range files {
		for _, uid := range f.UIDs {
			wanted[uid] = true
		}
	}
	type row struct {
		section string
		id      int64
		uid     string
	}
	have := map[string]string{} // stamp -> version, across the sections
	var stale []row
	total := 0
	for key, ids := range w.Sections() {
		stamps, err := w.Projection.Stamps(ctx, ids.Section)
		if err != nil {
			return out, fmt.Errorf("read section %s: %w", key, err)
		}
		total += len(stamps)
		for uid, version := range stamps {
			if !wanted[uid] {
				stale = append(stale, row{key, ids.Section, uid})
				continue
			}
			have[uid] = version
		}
	}
	if !force && len(stale) > 0 && (len(files) == 0 || 2*len(stale) > total) {
		return out, fmt.Errorf("%w: %d of %d rows", ErrSyncRefused, len(stale), total)
	}
	var errs []error
	for _, r := range stale {
		lock := w.sectionLock(r.section)
		lock.Lock()
		err := w.Projection.Delete(ctx, r.id, r.uid)
		lock.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("remove %s from section %s: %w", r.uid, r.section, err))
			continue
		}
		out.Deleted++
	}
	for _, f := range files {
		if f.Version == "" {
			continue
		}
		current := true
		for _, uid := range f.UIDs {
			if v, ok := have[uid]; !ok || v != f.Version {
				current = false
				break
			}
		}
		if current {
			out.Current++
		} else {
			out.Needed = append(out.Needed, f.ID)
		}
	}
	sort.Strings(out.Needed)
	if len(errs) == 0 {
		w.syncWanted.Store(false)
	}
	return out, errors.Join(errs...)
}

// SyncWanted reports whether the pusher is asked for a sync: someone asked
// Plex to scan a provisioned library, which only the pusher can answer in
// full. Every answer to the pusher carries it until a sync arrives.
func (w *Watcher) SyncWanted() bool { return w.syncWanted.Load() }

// runPushed is Run for a pushed library: no informer, no cache; the tick
// places refreshes, sweeps what Plex refreshed, and holds every section's
// erased ratings and stuck posters right.
func (w *Watcher) runPushed(ctx context.Context) error {
	w.Logger.Info("the library is pushed: no clustarr resource is read")
	report(w.Counters.Synced, true)
	w.synced.Store(true)
	if w.Projection != nil && w.PMS != nil {
		go w.followRefreshes(ctx)
	}
	every := w.FlushEvery
	if every <= 0 {
		every = 5 * time.Second
	}
	passEvery := w.RatingsResync
	if passEvery <= 0 {
		passEvery = 10 * time.Minute
	}
	var nextPass time.Time // zero: the first tick with sections
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			w.sched.Flush(ctx)
			if w.Projection == nil || w.Sections == nil || len(w.Sections()) == 0 {
				continue
			}
			w.flushSweeps(ctx)
			if now := time.Now(); !now.Before(nextPass) {
				w.fillRatings(ctx, sectionKeys(w.Sections()))
				w.resyncPosters(ctx)
				nextPass = now.Add(passEvery)
			}
		}
	}
}

func sectionKeys(m map[string]SectionIDs) map[string]int64 {
	out := make(map[string]int64, len(m))
	for k, ids := range m {
		out[k] = ids.Section
	}
	return out
}

// fillRatings puts back the ratings a refresh erased in the sections, from
// the badges Plex stored at that refresh
// (plexproject.FillRatingsFromBadges).
func (w *Watcher) fillRatings(ctx context.Context, sections map[string]int64) {
	for key, section := range sections {
		lock := w.sectionLock(key)
		lock.Lock()
		n, err := w.Projection.FillRatingsFromBadges(ctx, section)
		lock.Unlock()
		if err != nil {
			inc(w.Counters.SeedErrors)
			w.Logger.Warn("projection: ratings from badges", "section", key, "err", err)
			continue
		}
		if n > 0 {
			w.Logger.Info("projection: erased ratings put back from Plex's badges", "section", key, "rows", n)
		}
	}
}
