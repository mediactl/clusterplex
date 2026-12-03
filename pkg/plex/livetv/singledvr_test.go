package livetv_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
	"github.com/mediactl/clusterplex/pkg/plex/livetv"
)

// single is p with one DVR over every block's device, on the whole lineup's
// guide (clustarr's status.dvr; its single-DVR design, 2026-11-16).
func single(p livetv.Provider) livetv.Provider {
	p.DVR = &livetv.DVR{Title: "polutv", GuideURI: "http://" + address + "/livetv/media/polutv/xmltv.xml", GuideHash: "whole-1"}
	return p
}

const singleLineup = "lineup://tv.plex.providers.epg.xmltv/http://" + address + "/livetv/media/polutv/xmltv.xml#polutv"

func deviceIDs(d plexapi.DVR) []string {
	var out []string
	for _, dev := range d.Devices {
		out = append(out, dev.DeviceID)
	}
	return out
}

func TestOneDVRHoldsEveryBlocksDevice(t *testing.T) {
	r := newRig(t)
	p := single(provider(r.block(0), r.block(1), r.block(2)))

	res := r.converge(t, 16, p)
	writes := r.pms.takeWrites()
	assert.True(t, res.DVRChanged)

	devs, dvrs := r.pms.state()
	require.Len(t, devs, 3)
	require.Len(t, dvrs, 1, "one DVR, not one a block")
	assert.Equal(t, singleLineup, dvrs[0].Lineup)
	assert.ElementsMatch(t, []string{"B0000000", "B0000001", "B0000002"}, deviceIDs(dvrs[0]))
	assert.Equal(t, 1, count(writes, "POST /livetv/dvrs")-count(writes, "POST /livetv/dvrs/"), "one create")
	assert.Equal(t, 2, count(writes, "PUT /livetv/dvrs/"), "the other two devices are attached")
	for _, d := range devs {
		assert.Equal(t, 1, r.pms.saves[string(d.Key)], "each device keeps a map of its own: %s", d.DeviceID)
	}
	assert.Equal(t, 0, count(writes, "POST /livetv/dvrs/"), "no reload: the saves loaded the guide")

	t.Run("a second pass writes nothing", func(t *testing.T) {
		res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		assert.Equal(t, livetv.Converged, res.Status)
		assert.Empty(t, r.pms.takeWrites())
	})

	t.Run("the whole guide's new hash reloads the one guide once", func(t *testing.T) {
		p.DVR.GuideHash = "whole-2"
		r.converge(t, 4, p)
		assert.Equal(t, []string{"POST /livetv/dvrs/" + string(dvrs[0].Key) + "/reloadGuide"}, r.pms.takeWrites())
	})

	t.Run("a block's guide hash is not the DVR's", func(t *testing.T) {
		p.Blocks[1].GuideHash = "moved"
		r.converge(t, 2, p)
		assert.Empty(t, r.pms.takeWrites())
	})

	t.Run("a new block's device is attached", func(t *testing.T) {
		p.Blocks = append(p.Blocks, r.block(3))
		r.converge(t, 6, p)
		_, dvrs := r.pms.state()
		require.Len(t, dvrs, 1)
		assert.Len(t, dvrs[0].Devices, 4)
	})
}

// The cutover: a provider with a DVR a block moves onto one DVR. Each block
// DVR is deleted, between guide loads, and its device joins the one DVR.
func TestAProviderMovesFromADVRABlockToOneDVR(t *testing.T) {
	r := newRig(t)
	p := provider(r.block(0), r.block(1), r.block(2))
	r.converge(t, 8, p)
	_, before := r.pms.state()
	require.Len(t, before, 3)
	r.pms.takeWrites()

	p = single(p)
	res := r.converge(t, 24, p)
	assert.True(t, res.DVRChanged)
	devs, dvrs := r.pms.state()
	require.Len(t, devs, 3, "the devices are the same")
	require.Len(t, dvrs, 1)
	assert.Equal(t, singleLineup, dvrs[0].Lineup)
	assert.Len(t, dvrs[0].Devices, 3)
	writes := r.pms.takeWrites()
	assert.Equal(t, 3, count(writes, "DELETE /livetv/dvrs/"))
	assert.Equal(t, 0, count(writes, "DELETE /media/grabbers/devices/"), "no device is removed")
	assert.Equal(t, 0, count(writes, "POST /media/grabbers/devices"), "nor registered again")
	for _, d := range devs {
		assert.Equal(t, 2, r.pms.saves[string(d.Key)], "the map is saved again on the new DVR: %s", d.DeviceID)
	}
}

// The way back: status.dvr gone, the one DVR is deleted and each block gets
// its own again.
func TestAProviderMovesBackToADVRABlock(t *testing.T) {
	r := newRig(t)
	p := provider(r.block(0), r.block(1), r.block(2))
	r.converge(t, 16, single(p))
	_, dvrs := r.pms.state()
	require.Len(t, dvrs, 1)
	r.pms.takeWrites()

	r.converge(t, 24, p)
	devs, dvrs := r.pms.state()
	require.Len(t, devs, 3)
	require.Len(t, dvrs, 3)
	for i, d := range dvrs {
		assert.Equal(t, []string{fmt.Sprintf("B000000%d", i)}, deviceIDs(d))
		assert.Contains(t, d.Lineup, "/hdhr/")
	}
	assert.Equal(t, 1, count(r.pms.takeWrites(), "DELETE /livetv/dvrs/"))
}

// A create that fails after the block DVRs are gone is tried again: the
// pass reports it, and a later one makes the DVR.
func TestAFailedCreateOfTheOneDVRIsTriedAgain(t *testing.T) {
	r := newRig(t)
	p := provider(r.block(0), r.block(1))
	r.converge(t, 8, p)
	p = single(p)
	r.pms.failOnce(http.MethodPost, "/livetv/dvrs", http.StatusInternalServerError)

	failed := false
	for range 24 {
		res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		r.pms.endLoad()
		if err != nil {
			failed = true
			assert.Equal(t, livetv.Pending, res.Status)
			continue
		}
		if res.Status == livetv.Converged {
			break
		}
	}
	require.True(t, failed, "the create failed once")
	_, dvrs := r.pms.state()
	require.Len(t, dvrs, 1)
	assert.Len(t, dvrs[0].Devices, 2)
}

// Under the managers' guide builder the one DVR's guide is asked for once a
// pass with the whole guide's URL and hash, PMS never reloads it, and the
// loads its create and saves start are cancelled rather than waited out: a
// whole lineup's load is half an hour, and every write waits for it.
func TestTheOneDVRsGuideIsTheBuilders(t *testing.T) {
	r := newRig(t)
	built := &fakeXMLTVGuides{}
	r.conv.XMLTVGuides = built
	r.conv.GuideEmpty = nil
	p := single(provider(r.block(0), r.block(1), r.block(2)))

	for i := 0; ; i++ {
		require.Less(t, i, 40, "no convergence")
		res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		if res.Status == livetv.Converged { // no load is ended by the test
			break
		}
	}
	_, dvrs := r.pms.state()
	require.Len(t, dvrs, 1)
	assert.Len(t, dvrs[0].Devices, 3)
	assert.NotEmpty(t, r.pms.takeCancelled(), "PMS's loads were cancelled")
	writes := r.pms.takeWrites()
	assert.Equal(t, 0, count(writes, "POST /livetv/dvrs/"), "no reload")
	wants := built.take()
	require.NotEmpty(t, wants)
	for _, w := range wants {
		assert.Equal(t, dvrs[0].UUID+" http://"+address+"/livetv/media/polutv/xmltv.xml whole-1", w)
	}
}

// A DVR made for a built guide is opened by PMS before the build exists,
// and PMS's own first load, whose end would have it open the guide again,
// is cancelled: PMS serves an empty guide for good (talos, 2026-11-16: 796
// channels and 132,893 airings built, and an empty grid until a restart by
// hand). Once every map is saved and the build holds airings, a guide PMS
// serves nothing of has this pod's PMS restarted, once.
func TestABuiltGuidePMSDoesNotServeRestartsPMSOnce(t *testing.T) {
	r := newRig(t)
	r.conv.XMLTVGuides = &fakeXMLTVGuides{}
	now := time.Unix(1792540000, 0)
	started := now.Add(-time.Hour)
	built := false
	r.conv.Now = func() time.Time { return now }
	r.conv.PMSStarted = func() time.Time { return started }
	swapping := false
	r.conv.GuideHorizon = func(context.Context, string) (time.Time, error) {
		if swapping {
			return time.Time{}, errors.New("relation does not exist")
		}
		if !built {
			return time.Time{}, nil
		}
		return now.Add(14 * 24 * time.Hour), nil
	}
	p := single(provider(r.block(0), r.block(1)))
	run := func() livetv.Result {
		t.Helper()
		res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		return res
	}
	for i := 0; ; i++ {
		require.Less(t, i, 40, "the maps are never saved")
		res := run()
		require.False(t, res.RestartSelf, "nothing is built yet")
		devs, _ := r.pms.state()
		if len(devs) == 2 && r.pms.saves[string(devs[0].Key)] == 1 && r.pms.saves[string(devs[1].Key)] == 1 {
			break
		}
	}
	require.Zero(t, r.pms.gridReads, "a guide not built is not asked about")

	assert.Equal(t, livetv.Waiting, run().Status, "the next pass comes soon while the guide is not built: the cutover is not over")
	swapping = true
	assert.Equal(t, livetv.Waiting, run().Status, "nor is it over while the build's schema cannot be read")
	swapping = false

	built = true
	res := run()
	assert.True(t, res.RestartSelf, "the build holds airings PMS does not serve")
	assert.Equal(t, livetv.Waiting, res.Status)
	assert.False(t, run().RestartSelf, "asked once per start of PMS")

	started = now.Add(time.Minute) // PMS restarted and opened the build
	now = now.Add(2 * time.Minute)
	r.pms.servesGuides = true
	res = run()
	assert.False(t, res.RestartSelf)
	assert.Equal(t, livetv.Converged, res.Status)
	reads := r.pms.gridReads
	run()
	assert.Equal(t, reads, r.pms.gridReads, "a guide PMS serves is not asked about again")
}

// PMS loads a DVR's guide on its own account too: at its start, and nightly.
// A load of the one DVR's guide is the whole lineup's, half an hour at a
// core on the owner's server, for a file nobody reads. With every DVR of
// this PMS a provider's one DVR on a built guide, any load is cancelled,
// whenever it runs.
func TestPMSsOwnLoadsOfTheOneDVRsGuideAreCancelled(t *testing.T) {
	r := newRig(t)
	r.conv.XMLTVGuides = &fakeXMLTVGuides{}
	now := time.Unix(1792540000, 0)
	r.conv.Now = func() time.Time { return now }
	p := single(provider(r.block(0), r.block(1)))
	for i := 0; ; i++ {
		require.Less(t, i, 40, "no convergence")
		res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		if res.Status == livetv.Converged {
			break
		}
	}
	r.pms.takeCancelled()

	now = now.Add(6 * time.Hour) // long past any save's window
	r.pms.startLoad()
	_, err := r.conv.Run(t.Context(), []livetv.Provider{p})
	require.NoError(t, err)
	assert.Len(t, r.pms.takeCancelled(), 1, "PMS's own load of the built guide")

	t.Run("not while another DVR's guide is PMS's own", func(t *testing.T) {
		r.pms.addReal()
		r.pms.startLoad()
		_, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		assert.Empty(t, r.pms.takeCancelled())
		r.pms.endLoad()
	})
}

// A pass cancels PMS's own load of a built guide, but passes are a
// provisioning period apart: on talos the nightly load ran three minutes at
// one and a half cores each day before one came (2026-12-02). The holder
// follows PMS's activity notifications and cancels it as it starts.
func TestPMSsOwnLoadIsCancelledAsItStarts(t *testing.T) {
	r := newRig(t)
	r.conv.XMLTVGuides = &fakeXMLTVGuides{}
	now := time.Unix(1792540000, 0)
	r.conv.Now = func() time.Time { return now }
	p := single(provider(r.block(0), r.block(1)))
	for i := 0; ; i++ {
		require.Less(t, i, 40, "no convergence")
		res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		if res.Status == livetv.Converged {
			break
		}
	}
	r.pms.takeCancelled()
	now = now.Add(6 * time.Hour) // long past any save's window

	var cancelled []string
	took := func() []string {
		cancelled = append(cancelled, r.pms.takeCancelled()...)
		return cancelled
	}
	follow := func() context.CancelFunc {
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); r.conv.FollowOwnLoads(ctx) }()
		require.Eventually(t, func() bool { return r.pms.streaming() == 1 }, 5*time.Second, 5*time.Millisecond)
		return func() { stop(); <-done }
	}

	stop := follow()
	r.pms.startLoad()
	require.Eventually(t, func() bool { return len(took()) == 1 }, 5*time.Second, 5*time.Millisecond,
		"PMS's own load is cancelled with no pass run")
	assert.Equal(t, []string{"pms"}, cancelled)
	stop()

	t.Run("a load running when the stream opens", func(t *testing.T) {
		cancelled = nil
		r.pms.startLoad() // no stream open: PMS announces it to nobody
		stop := follow()
		defer stop()
		require.Eventually(t, func() bool { return len(took()) == 1 }, 5*time.Second, 5*time.Millisecond)
	})

	t.Run("not once another DVR's guide is PMS's own", func(t *testing.T) {
		cancelled = nil
		r.pms.addReal()
		_, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		stop := follow()
		defer stop()
		r.pms.startLoad()
		assert.Never(t, func() bool { return len(took()) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
			"PMS's activities do not say whose guide a load is")
		r.pms.endLoad()
	})
}

// A guide PMS still serves nothing of after the restart is not one it opened
// too early: PMS is restarted once, never in a loop.
func TestABuiltGuideStillUnservedAfterTheRestartIsLeft(t *testing.T) {
	r := newRig(t)
	r.conv.XMLTVGuides = &fakeXMLTVGuides{}
	now := time.Unix(1792540000, 0)
	started := now.Add(-time.Hour)
	r.conv.Now = func() time.Time { return now }
	r.conv.PMSStarted = func() time.Time { return started }
	r.conv.GuideHorizon = func(context.Context, string) (time.Time, error) { return now.Add(24 * time.Hour), nil }
	p := single(provider(r.block(0)))
	restarts := 0
	for range 40 {
		res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		if res.RestartSelf {
			restarts++
			started = now.Add(time.Second) // PMS restarted, and serves nothing still
			now = now.Add(time.Minute)
		}
		if res.Status == livetv.Converged {
			break
		}
	}
	assert.Equal(t, 1, restarts)
	res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
	require.NoError(t, err)
	assert.Equal(t, livetv.Converged, res.Status, "left as it is, the passes at their usual pace")
}

// The pass that saves the last device's map asks about the guide at its
// first block, before that save: it must not read as converged, or the
// guide stays empty for a provisioning period (talos, 2026-11-16: ten
// minutes between the last map and the restart that opened the guide).
func TestNoPassConvergesBeforeTheBuiltGuideIsAskedAbout(t *testing.T) {
	r := newRig(t)
	r.conv.XMLTVGuides = &fakeXMLTVGuides{}
	now := time.Unix(1792540000, 0)
	r.conv.Now = func() time.Time { return now }
	r.conv.PMSStarted = func() time.Time { return now.Add(-time.Hour) }
	r.conv.GuideHorizon = func(context.Context, string) (time.Time, error) { return now.Add(24 * time.Hour), nil }
	p := single(provider(r.block(0), r.block(1), r.block(2)))
	for i := 0; ; i++ {
		require.Less(t, i, 60, "PMS was never restarted")
		res, err := r.conv.Run(t.Context(), []livetv.Provider{p})
		require.NoError(t, err)
		if res.RestartSelf {
			break
		}
		require.NotEqual(t, livetv.Converged, res.Status, "pass %d converged with the built guide unserved", i)
	}
}

// TestABlockGoneFromTheOneDVRTakesOnlyItsDevice: a block the provider no
// longer publishes (a category that lost its last channel) loses its
// device, detached from the one DVR first, and the DVR stays with the
// others' devices, its recording rules and its guide. Deleting the device's
// DVRs, right for a DVR a block, deleted the one DVR of every block (rig,
// 2026-11-16: DVR 37 gone with one of its two blocks); PMS's own
// DELETE /livetv/dvrs/<key>/devices/<device> keeps it, the DVR's first
// device included (rig, same day).
func TestABlockGoneFromTheOneDVRTakesOnlyItsDevice(t *testing.T) {
	r := newRig(t)
	p := single(provider(r.block(0), r.block(1), r.block(2)))
	r.converge(t, 16, p)
	_, before := r.pms.state()
	require.Len(t, before, 1)
	r.pms.takeWrites()

	for _, gone := range []int{2, 0} { // the last block, then the DVR's first
		p.Blocks = slices.DeleteFunc(p.Blocks, func(b livetv.Block) bool { return b.DeviceID == r.block(gone).DeviceID })
		r.converge(t, 8, p)
		writes := r.pms.takeWrites()
		devs, dvrs := r.pms.state()
		require.Len(t, dvrs, 1, "the one DVR stays")
		assert.Equal(t, before[0].Key, dvrs[0].Key)
		assert.Len(t, dvrs[0].Devices, len(p.Blocks))
		assert.Len(t, devs, len(p.Blocks))
		assert.Equal(t, 0, count(writes, "DELETE /livetv/dvrs/"+string(dvrs[0].Key))-count(writes, "DELETE /livetv/dvrs/"+string(dvrs[0].Key)+"/devices/"), "the DVR is never deleted")
		assert.Equal(t, 1, count(writes, "DELETE /livetv/dvrs/"+string(dvrs[0].Key)+"/devices/"), "the device is detached")
	}
}

// TestABlockBackOnTheOneDVRSavesItsMapAgain: a block that left the one DVR
// and comes back with the lineup it had is a new device with no channel
// map, on the DVR its Lease's note names: the note of the old device's save
// is no save of this one's (rig, 2026-11-16: the device sat attached with
// none of its 398 channels enabled).
func TestABlockBackOnTheOneDVRSavesItsMapAgain(t *testing.T) {
	r := newRig(t)
	p := single(provider(r.block(0), r.block(1), r.block(2)))
	r.converge(t, 16, p)
	p.Blocks = p.Blocks[:2]
	r.converge(t, 8, p)
	r.pms.takeWrites()

	p.Blocks = append(p.Blocks, r.block(2))
	r.converge(t, 8, p)
	devs, dvrs := r.pms.state()
	require.Len(t, dvrs, 1)
	require.Len(t, dvrs[0].Devices, 3)
	for _, d := range devs {
		if d.DeviceID == r.block(2).DeviceID {
			assert.Equal(t, 1, count(r.pms.takeWrites(), "PUT /media/grabbers/devices/"+string(d.Key)+"/channelmap"), "the returned device's map is saved")
		}
	}
}
