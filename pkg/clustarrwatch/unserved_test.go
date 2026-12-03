package clustarrwatch_test

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
)

// errorCount is a slog handler counting records at error.
type errorCount struct {
	slog.Handler
	n *atomic.Int32
}

func (e errorCount) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		e.n.Add(1)
	}
	return nil
}
func (e errorCount) Enabled(context.Context, slog.Level) bool { return true }

// unservedWatch runs a projecting watcher whose apiserver stops serving
// movies while served is false (a list answers NotFound, as a deleted CRD
// does).
func unservedWatch(t *testing.T, served *atomic.Bool, objs ...runtime.Object) (*recordingProjector, *counts, *atomic.Int32) {
	t.Helper()
	dyn := fakeDynamic(objs...)
	dyn.PrependReactor("list", "movies", func(k8stesting.Action) (bool, runtime.Object, error) {
		if served.Load() {
			return false, nil, nil
		}
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Group: "catalog.clustarr.io", Resource: "movies"}, "")
	})
	rp := &recordingProjector{}
	errs := &atomic.Int32{}
	_, _, cs := startWith(t, &pms{}, func(w *clustarrwatch.Watcher) {
		withProjection(rp, time.Hour)(w)
		w.Dynamic = dyn
		w.ServedEvery = 20 * time.Millisecond
		w.Logger = slog.New(errorCount{slog.DiscardHandler, errs})
	}, objs...)
	return rp, cs, errs
}

func ratingRuns(rp *recordingProjector) int {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	return rp.ratingRuns[1]
}

// A resource the apiserver does not serve at start holds the projection:
// nothing is reconciled, rated or deleted, the error is logged once, and
// the watch resumes when the resource comes back.
func TestAResourceTheApiserverDoesNotServeAtStartHoldsTheProjection(t *testing.T) {
	var served atomic.Bool
	rp, cs, errs := unservedWatch(t, &served, mediaFile("f1", "/data/media/movies/Heat (1995)/Heat.mkv"), movie("m1", "Heat"))
	require.Eventually(t, func() bool { return cs.get("unsynced") > 0 }, 5*time.Second, 5*time.Millisecond)
	time.Sleep(200 * time.Millisecond) // many probes and flush ticks
	require.Equal(t, int32(1), errs.Load(), "one error, not one per probe")
	require.Empty(t, rp.Reconciled())
	require.Empty(t, rp.Deleted())
	require.Zero(t, ratingRuns(rp))

	served.Store(true)
	require.Eventually(t, func() bool { return cs.get("synced") > 0 && len(rp.Reconciled()) > 0 }, 5*time.Second, 5*time.Millisecond)
	require.Empty(t, rp.Deleted())
}

// A resource that stops being served after the sync holds every pass, and
// the passes resume when it is back; the cache emptying meanwhile is never
// read as an empty library.
func TestAResourceThatStopsBeingServedHoldsTheProjection(t *testing.T) {
	var served atomic.Bool
	served.Store(true)
	rp, cs, errs := unservedWatch(t, &served, mediaFile("f1", "/data/media/movies/Heat (1995)/Heat.mkv"), movie("m1", "Heat"))
	require.Eventually(t, func() bool { return ratingRuns(rp) > 0 }, 5*time.Second, 5*time.Millisecond)
	require.Zero(t, errs.Load())

	served.Store(false)
	require.Eventually(t, func() bool { return errs.Load() == 1 && cs.get("unsynced") > 0 }, 5*time.Second, 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond) // a pass that began before the flip drains
	runs := ratingRuns(rp)
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, runs, ratingRuns(rp), "no pass runs while the resource is unserved")
	require.Equal(t, int32(1), errs.Load())
	require.Empty(t, rp.Deleted())

	served.Store(true)
	require.Eventually(t, func() bool { return ratingRuns(rp) > runs }, 5*time.Second, 5*time.Millisecond)
}
