package livetv

import (
	"cmp"
	"context"
	"time"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

// maxOwnLoadsBackoff caps the wait between reconnects to PMS's stream.
const maxOwnLoadsBackoff = 30 * time.Second

// FollowOwnLoads follows PMS's activity notifications until ctx ends and
// cancels each guide load as it starts, or as its next progress arrives,
// whenever the last pass found every DVR a provider's one DVR on a guide
// the managers build (ownLoadsOurs). Such a load is PMS's nightly one or
// its own at a start: the whole lineup into a file whose rename is
// refused. A pass cancels it too (cancelOwnLoads), but passes are
// provisioning periods apart, and on talos the nightly load ran three
// minutes at one and a half cores each day before one did (2026-12-02).
// Run it on the pod whose converger passes, beside them.
func (c *Converger) FollowOwnLoads(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		connected, err := c.followOwnLoadsOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff = time.Second
		}
		if c.Logger != nil {
			c.Logger.Debug("livetv: Plex's notification stream ended; reconnecting", "err", err, "in", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxOwnLoadsBackoff)
	}
}

// followOwnLoadsOnce reads one connection to the stream; connected reports
// whether PMS answered it. A load already running when it connects is
// cancelled at once.
func (c *Converger) followOwnLoadsOnce(ctx context.Context) (bool, error) {
	body, err := c.PMS.Notifications(ctx, "activity")
	if err != nil {
		return false, err
	}
	defer func() { _ = body.Close() }()
	asked := map[string]bool{}
	cancel := func(uuid string) {
		if uuid == "" || asked[uuid] || !c.ownLoadsOurs.Load() {
			return
		}
		asked[uuid] = true
		if err := c.PMS.CancelActivity(ctx, uuid); err != nil {
			c.log("Live TV: cancel PMS's own load of a guide the managers build as it starts", "activity", uuid, "err", err)
			return
		}
		c.log("Live TV: cancelled PMS's own load of a guide the managers build as it started", "activity", uuid)
	}
	if c.ownLoadsOurs.Load() {
		if acts, err := c.PMS.Activities(ctx); err == nil {
			for _, a := range acts {
				if a.Type == plexapi.ActivityGuideLoad {
					cancel(a.UUID)
				}
			}
		}
	}
	return true, plexapi.ReadActivities(body, func(n plexapi.ActivityNotification) {
		if n.Event == plexapi.ActivityEnded || n.Activity.Type != plexapi.ActivityGuideLoad {
			return
		}
		cancel(cmp.Or(n.Activity.UUID, n.UUID))
	})
}
