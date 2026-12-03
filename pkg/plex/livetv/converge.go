// Package livetv adds each clustarr IPTVProvider to Plex as DVRs (clustarr's
// Live TV spec 2026-10-07 §6.1, amended by its direct-tuners design
// 2026-10-27). clustarr splits a provider's channels into blocks of
// contiguous numbers, because PMS takes at most ~454 channels in one
// device's channel map; each block is one HDHomeRun device at its own path
// on clustarr's livetv Service (status.blocks[].uri,
// http://<service>/hdhr/<deviceID>), which PMS reaches from its pod as it
// reaches every cluster Service, and one DVR over that block's slice of the
// guide. Nothing in a Plex pod proxies or listens for it. The lease holder
// registers each block it holds the Lease for, creates its DVR, saves its
// channel map and reloads its guide when they change. It manages only
// devices carrying a live block's device id or under a livetv Service's
// /hdhr/ (rule M): a block's device at any other URI is clustarr's at a
// stale address and is replaced. It never deletes, saves, reloads or creates
// a DVR while PMS loads a guide: a DVR deleted during provider.epg.load
// deadlocked PMS (recorded). Creating a DVR, saving a map and reloading a
// guide each start such a load, so a pass starts at most one, and it asks
// PMS again before every such write.
package livetv

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	plexapi "github.com/mediactl/clusterplex/pkg/plex/api"
)

// deviceIDPrefix is an HDHomeRun device's identifier before its device id.
const deviceIDPrefix = "device://tv.plex.grabbers.hdhomerun/"

// The labels on a block's Lease, which clustarr reads to show its owner.
const (
	LabelProvider = "clustarr.io/iptv-provider"
	LabelBlock    = "clustarr.io/iptv-block"
)

// The Event reasons recorded on an IPTVProvider.
const (
	ReasonProvisioned        = "DVRProvisioned"
	ReasonChannelMapSaved    = "DVRChannelMapSaved"
	ReasonFailed             = "DVRProvisionFailed"
	ReasonRemoved            = "DVRRemoved"
	ReasonBlockOwned         = "DVRBlockOwned"
	ReasonReplaced           = "DVRDeviceReplaced"
	ReasonStoredElsewhere    = "DVRDeviceStoredElsewhere"
	ReasonWaitingForGuide    = "DVRWaitingForGuide"
	ReasonChannelMapTooBig   = "DVRChannelMapTooLarge"
	ReasonPodsRestarted      = "DVRPodsRestarted"
	ReasonDVRListStale       = "DVRListStale"
	ReasonRevived            = "DVRDeviceRevived"
	ReasonGuideReopened      = "DVRGuideReopened"
	ReasonGuideRefreshed     = "DVRGuideRefreshed"
	ReasonRefreshWaiting     = "DVRGuideRefreshWaiting"
	ReasonChannelMapRestored = "DVRChannelMapRestored"
)

// Status is how far a pass got.
type Status string

const (
	Converged Status = "converged"
	// Waiting is a pass that only waited, for a guide load or for a dead
	// device PMS was asked to discover again: nothing failed.
	Waiting Status = "waiting"
	Pending Status = "pending"
	Errored Status = "error"
)

// Result is a pass's outcome.
type Result struct {
	Status Status
	// DVRChanged is a DVR created or deleted on this pass: every other
	// PMS caches its DVRs from its start, so they must restart.
	DVRChanged bool
	// Changed names the providers whose DVRs changed, for the restart's
	// Event.
	Changed []Provider
	// RestartSelf is this PMS's DVR list found older than a DVR another
	// pod made: this pod's PMS must restart to read it.
	RestartSelf bool
}

// Block is one of a provider's blocks, as clustarr publishes it in
// status.blocks.
type Block struct {
	Start, DeviceID, FriendlyName, GuidePath string
	LineupHash, GuideHash                    string
	// Lineup is a Plex block's cloud lineup
	// (lineup://tv.plex.providers.epg.cloud/<id>#<title>): its DVR is
	// created with it, its channel map is the tuner's <uri>/plexmap.json,
	// and its guide is Plex's own, never reloaded. Empty for a block on
	// clustarr's XMLTV guide.
	Lineup string
	// Path is the block's device under its provider's Address,
	// /hdhr/<deviceID>, and URI the device's address PMS registers,
	// http://<Address><Path>. An empty URI registers nothing.
	Path, URI string
}

// Provider is an IPTVProvider as the converger needs it.
type Provider struct {
	Namespace, Name, UID string
	Ready, Enabled       bool
	// Address is the livetv Service, host:port, every block's URI is on.
	Address string
	Blocks  []Block
	// DVR, when set, is the one DVR over every block's device (clustarr's
	// status.dvr, its single-DVR design 2026-11-16); nil is a DVR a block.
	DVR *DVR
}

// DVR is a provider's one DVR: its lineup's title, and the whole lineup's
// XMLTV guide and that guide's hash. PMS's limit is a device's channel map,
// not a DVR's channels, so the blocks' devices, each with its own map, share
// it.
type DVR struct {
	Title, GuideURI, GuideHash string
}

// groupKey keys what the converger keeps for p's one DVR, beside what it
// keeps by device id.
func groupKey(p Provider) string { return "dvr/" + p.key() }

func (p Provider) key() string { return p.Namespace + "/" + p.Name }

// LeaseClient takes and renews a block's Lease (leases.go).
type LeaseClient interface {
	// Acquire takes or renews the Lease name in namespace for identity.
	Acquire(ctx context.Context, namespace, name, identity string, labels map[string]string) (Lease, error)
	// Annotate sets annotations on a Lease identity holds.
	Annotate(ctx context.Context, namespace, name, identity string, annotations map[string]string) error
}

// Lease is a block's Lease as Acquire left it.
type Lease struct {
	// Held is identity holding it; Holder names whoever does.
	Held   bool
	Holder string
	// Annotations are the holder's notes on it, none once it changed hands.
	Annotations map[string]string
}

// AnnotationSaved is the note on a block's Lease of what its holder last
// saved into PMS: the DVR, and its lineup and guide hashes (savedNote).
const AnnotationSaved = "livetv.clusterplex.io/saved"

// AnnotationRegistered is the note on a block's Lease of the URI its holder
// registered the device at and the URI PMS lists it under
// (registeredNote): a PMS that keeps another form of the URI must not have
// its device replaced again on every pass, deleting the DVR each time.
const AnnotationRegistered = "livetv.clusterplex.io/registered"

// LeaseName is the Lease cluster-plex holds while it registers a block.
func LeaseName(deviceID string) string { return "livetv-" + strings.ToLower(deviceID) }

// Event is one thing a pass did or failed to do, for a provider.
type Event struct {
	Namespace, Name, UID string
	Reason, Message      string
	Warning              bool
}

// CloudGuideBuilder builds Plex cloud lineup guides in place of PMS's
// loads (cmd/manager's cloudGuides; docs/superpowers/specs/2026-11-10-guide-writer-and-built-cloud-guide-design.md).
type CloudGuideBuilder interface {
	// Want is called each pass for a block on a cloud lineup: its DVR's
	// uuid, the lineup, the tuner's map at mapURI and that map's hash.
	Want(dvrUUID, lineup, mapURI, lineupHash string)
}

// XMLTVGuideBuilder builds the guides of blocks on clustarr's XMLTV in place
// of PMS's reloads (cmd/manager's xmltvGuides; clustarr's
// docs/superpowers/specs/2026-11-10-livetv-custom-guides-design.md §5.8).
type XMLTVGuideBuilder interface {
	// Want is called each pass for an XMLTV block whose channel map is
	// saved: its DVR's uuid, the guide's URL (the one PMS loads) and the
	// guide's hash.
	Want(dvrUUID, guideURL, guideHash string)
}

// Converger runs passes. It is used from one goroutine at a time.
type Converger struct {
	PMS *plexapi.Client
	// Language is the DVR's guide language. Default "eng".
	Language string
	// Identity is this installation's PMS machine identifier, the holder
	// of the blocks' Leases: every pod of one installation shares it.
	Identity string
	Leases   LeaseClient
	// PMSStarted is when this pod's PMS last started, which tells a DVR
	// list it reread from one it has not (nil: never).
	PMSStarted func() time.Time
	Logger     *slog.Logger
	Record     func(Event)
	// GuideEmpty reports a DVR's guide holding no airings; nil skips the
	// check. A guide's schema is empty after its first start
	// (docs/superpowers/specs/2026-10-20-epg-in-postgresql-design.md), and
	// a pod's SQLite guide after its pod is replaced, while the Lease note
	// still says the guide was loaded, so nothing else would reload it.
	GuideEmpty func(ctx context.Context, dvrUUID string) (bool, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// CloudRefresh is the UTC hours [start, end) within which a Plex cloud
	// lineup's guide that runs short is reloaded whole (refreshCloudGuide);
	// the zero window never reloads one. The pods run in UTC: 8-11 is
	// 02:00-05:00 US Central standard time.
	CloudRefresh [2]int
	// GuideHorizon reports when a DVR's guide ends, the latest airing's end,
	// read from its schema; the zero time for a guide with no airings. Nil
	// never reloads a cloud guide.
	GuideHorizon func(ctx context.Context, dvrUUID string) (time.Time, error)
	// CloudGuides builds a Plex cloud lineup's guide in place of PMS's own
	// loads, when set (plex.liveTV.cloudGuide "manager"): each pass tells
	// it every cloud block's DVR, lineup and tuner map, the reload of a
	// guide that runs short is its, not PMS's, and the whole load PMS starts
	// at a map save is cancelled -- a load writes its own file, so the
	// cancel leaves the live guide as it was.
	CloudGuides CloudGuideBuilder
	// XMLTVGuides builds an XMLTV block's guide in place of PMS's reloads,
	// when set (plex.liveTV.xmltvGuide "manager"): PMS's own load is the
	// DVR's first fill, which pairs the channel map; once the map is saved
	// each pass tells the builder the block's DVR, guide URL and guide hash,
	// the load a map save starts is cancelled, and a guide-hash move is the
	// builder's, never a reloadGuide.
	XMLTVGuides XMLTVGuideBuilder
	// HTTP fetches a Plex block's channel map from the tuner; nil is a
	// client with a 10 s timeout.
	HTTP *http.Client

	mu sync.Mutex
	// ownLoadsOurs is whether the last pass ended with every DVR PMS has a
	// provider's one DVR on a guide the managers build (onlyBuiltDVRs):
	// any guide load PMS starts until the next pass is then its own, for a
	// file whose rename is refused, and FollowOwnLoads cancels it as it
	// starts. False while a pass runs, which cancels what it must itself.
	ownLoadsOurs atomic.Bool
	// saved is, by device id, the lineup and guide hashes last sent to PMS.
	// In memory only: a restart saves each map and reloads each guide once.
	saved map[string]savedHashes
	// told dedupes the messages a pass would otherwise repeat every time.
	told map[string]string
	// removalsHeld is whether the last pass kept the devices no block
	// names because a block failed to converge, so the hold is logged once.
	removalsHeld bool
	// held is, by device id, the Leases this converger holds, renewed even
	// on a pass that cannot reach PMS: the device is still in PMS, and a
	// lapse would let another installation register the block beside it.
	held map[string]heldLease
	// stale is, by device id, the devices staleList asked a restart for.
	stale map[string]staleDVR
	// revived is, by device id, when PMS was last asked to discover a
	// device it had marked dead again, so a device that stays dead (its
	// tuner down) is asked about once a reviveEvery, not every pass.
	revived map[string]time.Time
	// emptyReloaded is, by device id, when an empty guide was last
	// reloaded: a guide its feed leaves empty is tried again only hourly.
	emptyReloaded map[string]time.Time
	// cloudReloaded is, by device id, when a cloud guide's daily reload
	// was last asked for: PMS moves the DVR's refreshedAt only when the
	// load ends, half an hour later, so the ask is not repeated meanwhile.
	cloudReloaded map[string]time.Time
	// cancelLoadsUntil is, by block, until when PMS's loads of a guide the
	// managers build are cancelled after a map save (cancelBuiltLoads).
	cancelLoadsUntil map[string]time.Time
	// xmltvAsked is, by DVR uuid, the XMLTV guides this converger has asked
	// XMLTVGuides for: from then on the builder fills the guide, so an empty
	// one is no longer PMS's to reload (a load of a guide the managers build
	// is refused at its rename).
	xmltvAsked map[string]bool
	// addresses is every livetv Service address a live provider has named
	// since this converger started, so a deleted provider's devices and
	// DVRs, still under its Service, are found and removed.
	addresses map[string]bool
	// registered is, by device id, the URI each block was registered at
	// and the URI PMS lists it under, as AnnotationRegistered notes it.
	registered map[string]registeredNote
	// mapChecked is, by device id, when a Plex block's saved map was last
	// read back from PMS and the DVR's refreshedAt then; mapRestored when
	// a map PMS had replaced was last saved again (restoreMap).
	mapChecked  map[string]mapCheck
	mapRestored map[string]time.Time
	// served is, by DVR uuid, a one DVR's built guide PMS was seen to serve,
	// and reopenAsked when this pod's PMS was last restarted to open one it
	// served nothing of (reopen).
	served      map[string]bool
	reopenAsked map[string]time.Time
}

// mapCheck is one look at a device's saved channel map.
type mapCheck struct {
	at          time.Time
	refreshedAt int64
}

// mapCheckEvery is how often a Plex block's saved map is read back from
// PMS between guide loads; a load's end (the DVR's refreshedAt moving)
// reads it at once, since a load that fails is when PMS replaces it.
const mapCheckEvery = 10 * time.Minute

// mapRestoreEvery bounds how often a replaced map is saved again: every
// save starts a whole guide load (about 30 min for 233 channels), so a PMS
// that replaces the map at every load's end is told once an hour, not
// kept loading.
const mapRestoreEvery = time.Hour

// emptyGuideRetry is how soon an empty guide is reloaded again.
const emptyGuideRetry = time.Hour

// cloudHorizonFloor is how far ahead a cloud guide must reach: PMS's own
// nightly refresh (the RefreshEpgGuides butler task, kept on for Live TV
// since 2026-11-04) extends it two days at a time within a 14-day window,
// so a guide that ends within a week has gone a week without one, and the
// lease holder reloads it whole in the CloudRefresh window.
const cloudHorizonFloor = 7 * 24 * time.Hour

func (c *Converger) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

type heldLease struct {
	namespace string
	labels    map[string]string
}

// staleDVR is a device whose DVR this PMS did not list, and when this
// converger asked for its PMS's restart.
type staleDVR struct {
	parent int
	at     time.Time
}

type savedHashes struct{ lineup, guide string }

// savedNote is AnnotationSaved's value: what was saved, and for which DVR,
// so a DVR made again is saved again.
type savedNote struct {
	DVR    string `json:"dvr"`
	Lineup string `json:"lineup"`
	Guide  string `json:"guide"`
}

// registeredNote is AnnotationRegistered's value.
type registeredNote struct {
	URI    string `json:"uri"`
	Stored string `json:"stored"`
}

func (c *Converger) record(p Provider, reason, msg string, warning bool) {
	if c.Logger != nil {
		lvl := slog.LevelInfo
		if warning {
			lvl = slog.LevelWarn
		}
		c.Logger.Log(context.Background(), lvl, "livetv: "+msg, "provider", p.key(), "reason", reason)
	}
	if c.Record != nil {
		c.Record(Event{Namespace: p.Namespace, Name: p.Name, UID: p.UID, Reason: reason, Message: msg, Warning: warning})
	}
}

// recordOnce records msg under key until a different msg replaces it.
func (c *Converger) recordOnce(key string, p Provider, reason, msg string, warning bool) {
	if c.told[key] == msg {
		return
	}
	c.told[key] = msg
	c.record(p, reason, msg, warning)
}

// errWaiting is a step a guide load postponed; the pass is Pending.
var errWaiting = errors.New("waiting for PMS to finish loading a guide")

// idle is errWaiting while PMS loads a guide, this pass's own or one PMS
// started itself. It asks PMS again every time: a pass runs for minutes,
// and the look it began with is stale by the time it deletes.
func (c *Converger) idle(ctx context.Context, ps *pass) error {
	if ps.guideBusy {
		return errWaiting
	}
	acts, err := c.PMS.Activities(ctx)
	if err != nil {
		return fmt.Errorf("list activities: %w", err)
	}
	for _, a := range acts {
		if a.Type == plexapi.ActivityGuideLoad {
			ps.guideBusy = true
			return errWaiting
		}
	}
	return nil
}

// pass is one Run's view of PMS.
type pass struct {
	devices map[string]plexapi.Device // by device id, HDHomeRun only
	dvrs    []plexapi.DVR
	// guideBusy is PMS loading a guide, or this pass having started one.
	guideBusy bool
	// deadDevice is a block's device PMS listed dead at this pass: the pass
	// waits for PMS to list it alive again.
	deadDevice  bool
	changed     map[string]Provider
	restartSelf bool
	// ownLoads is this pass having looked for loads PMS runs on its own
	// account of built guides (cancelOwnLoads), and reopened the DVR uuids
	// it has asked PMS about (reopen): each once a pass.
	ownLoads bool
	reopened map[string]bool
	// unserved is a one DVR's built guide PMS does not serve yet: the pass
	// is Waiting, so the next comes soon and the cutover ends when the
	// guide shows, not a provisioning period later.
	unserved bool
	// converging is the providers this pass converges (Ready, Enabled,
	// with an address): the ones whose blocks a cancel waits for
	// (mapsPending). A provider left as it is keeps its Leases but is never
	// converged, so its saved maps are never read back and would read
	// unsaved for good.
	converging []Provider
}

// Run is one idempotent pass over every live provider (Live TV spec §6.1).
// A block's failure is recorded and makes the pass Pending; the other
// blocks still converge.
func (c *Converger) Run(ctx context.Context, live []Provider) (Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ownLoadsOurs.Store(false)
	if c.saved == nil {
		c.saved, c.told, c.held, c.stale = map[string]savedHashes{}, map[string]string{}, map[string]heldLease{}, map[string]staleDVR{}
		c.emptyReloaded, c.addresses, c.registered = map[string]time.Time{}, map[string]bool{}, map[string]registeredNote{}
		c.revived, c.cloudReloaded = map[string]time.Time{}, map[string]time.Time{}
		c.cancelLoadsUntil, c.xmltvAsked = map[string]time.Time{}, map[string]bool{}
		c.mapChecked, c.mapRestored = map[string]mapCheck{}, map[string]time.Time{}
		c.served, c.reopenAsked = map[string]bool{}, map[string]time.Time{}
	}
	devices, err := c.PMS.Devices(ctx)
	if err != nil {
		c.renewHeld(ctx)
		return Result{Status: Errored}, fmt.Errorf("list devices: %w", err)
	}
	dvrs, err := c.PMS.DVRs(ctx)
	if err != nil {
		c.renewHeld(ctx)
		return Result{Status: Errored}, fmt.Errorf("list DVRs: %w", err)
	}
	acts, err := c.PMS.Activities(ctx)
	if err != nil {
		c.renewHeld(ctx)
		return Result{Status: Errored}, fmt.Errorf("list activities: %w", err)
	}
	ps := &pass{devices: map[string]plexapi.Device{}, dvrs: dvrs, changed: map[string]Provider{}}
	ps.addDevices(devices)
	for _, a := range acts {
		if a.Type == plexapi.ActivityGuideLoad {
			ps.guideBusy = true
		}
	}

	live = slices.Clone(live)
	slices.SortFunc(live, func(a, b Provider) int { return strings.Compare(a.key(), b.key()) })
	named := map[string]bool{} // device ids of every live block
	for _, p := range live {
		if p.Address != "" {
			c.addresses[p.Address] = true
		}
		for _, b := range p.Blocks {
			if b.DeviceID != "" {
				named[strings.ToUpper(b.DeviceID)] = true
			}
		}
	}

	pending, waiting := false, false
	var errs []error
	fail := func(p Provider, what string, err error) {
		if errors.Is(err, errWaiting) {
			waiting = true
			return
		}
		pending = true
		if p.UID != "" {
			c.record(p, ReasonFailed, what+": "+err.Error(), true)
		}
		errs = append(errs, fmt.Errorf("%s %s: %w", p.key(), what, err))
	}
	for _, p := range live {
		if p.Ready && p.Enabled && p.Address != "" {
			ps.converging = append(ps.converging, p)
		}
	}
	for _, p := range live {
		if !p.Ready || !p.Enabled || p.Address == "" {
			// Left as it is, but its devices are still in this PMS: keep
			// their Leases.
			for _, b := range p.Blocks {
				if err := c.keep(ctx, p, b, ps); err != nil {
					fail(p, "block "+b.Start, err)
				}
			}
			continue
		}
		bs := slices.Clone(p.Blocks)
		slices.SortFunc(bs, func(a, b Block) int { return compareNumbers(a.Start, b.Start) })
		for _, b := range bs {
			if b.DeviceID == "" {
				continue
			}
			if err := c.converge(ctx, p, b, ps); err != nil {
				fail(p, "block "+b.Start, err)
			}
		}
	}

	// Managed rows no live block names: a removed block, a gone provider.
	// Not on a pass a block failed on: a block that moved to a new device
	// (argon-tv onto Plex's own guide, 2026-11-04) named it before the
	// tuner served it, PMS could not fetch it ("POST /media/grabbers/devices:
	// plex: not found"), and the old device's DVR was deleted at once, so
	// Plex had no Live TV until the add succeeded 90 s later. The old device
	// and its DVR stay until every block is in.
	gone := Provider{Name: "(gone)"}
	if pending {
		if !c.removalsHeld {
			c.log("a block did not converge; the devices no block names stay until it does")
		}
		c.removalsHeld = true
	} else {
		c.removalsHeld = false
		for id, dev := range ps.devices {
			if named[id] || !c.underService(dev.URI) {
				continue
			}
			if err := c.remove(ctx, gone, dev, ps); err != nil {
				fail(gone, "device "+dev.UUID, err)
			}
		}
	}
	for _, d := range ps.ghosts(c.underService) {
		if err := c.idle(ctx, ps); err != nil {
			fail(gone, "ghost DVR "+string(d.Key), err)
			continue
		}
		if err := c.deleteDVR(ctx, ps, d.Key); err != nil {
			fail(gone, "ghost DVR "+string(d.Key), err)
			continue
		}
		ps.changed[gone.key()] = gone
		c.log("deleted ghost DVR "+string(d.Key), "lineup", d.Lineup)
	}

	res := Result{Status: Converged, DVRChanged: len(ps.changed) > 0, RestartSelf: ps.restartSelf}
	for _, p := range ps.changed {
		if p.UID != "" {
			res.Changed = append(res.Changed, p)
		}
	}
	slices.SortFunc(res.Changed, func(a, b Provider) int { return strings.Compare(a.key(), b.key()) })
	switch {
	case pending:
		res.Status = Pending
	case waiting, ps.deadDevice, ps.unserved:
		res.Status = Waiting
	}
	// Read again: the pass may have made or deleted a DVR, and a new
	// DVR's first load is never PMS's own.
	if c.XMLTVGuides != nil {
		if dvrs, err := c.PMS.DVRs(ctx); err == nil {
			c.ownLoadsOurs.Store(onlyBuiltDVRs(dvrs, ps.converging))
		}
	}
	return res, errors.Join(errs...)
}

func (c *Converger) log(msg string, args ...any) {
	if c.Logger != nil {
		c.Logger.Info("livetv: "+msg, args...)
	}
}

// acquire takes or renews block b's Lease, reporting when another
// installation holds it.
func (c *Converger) acquire(ctx context.Context, p Provider, b Block, ps *pass) (Lease, error) {
	id := strings.ToUpper(b.DeviceID)
	labels := map[string]string{LabelProvider: p.Name, LabelBlock: b.Start}
	lease, err := c.Leases.Acquire(ctx, p.Namespace, LeaseName(id), c.Identity, labels)
	if err != nil {
		return Lease{}, fmt.Errorf("lease %s: %w", LeaseName(id), err)
	}
	if holder := lease.Holder; !lease.Held {
		delete(c.held, id)
		if dev, ok := ps.devices[id]; ok && b.URI != "" && sameURL(dev.URI, b.URI) {
			// Its DVR is left in place: deleting it deletes its
			// recording rules, which is for a person to decide.
			c.recordOnce("owned/"+id, p, ReasonBlockOwned,
				fmt.Sprintf("block %s (device %s) is registered by %s, and this Plex has its device and DVR too: two installations now serve the block. Delete the DVR in one of them", b.Start, id, holder), true)
			return lease, nil
		}
		c.recordOnce("owned/"+id, p, ReasonBlockOwned,
			fmt.Sprintf("block %s (device %s) is registered by %s; skipping it", b.Start, id, holder), false)
		return lease, nil
	}
	delete(c.told, "owned/"+id)
	c.held[id] = heldLease{namespace: p.Namespace, labels: labels}
	return lease, nil
}

// keep renews the Lease of a block whose provider is left as it is, while
// this PMS has the block's device.
func (c *Converger) keep(ctx context.Context, p Provider, b Block, ps *pass) error {
	if b.DeviceID == "" || b.URI == "" {
		return nil
	}
	id := strings.ToUpper(b.DeviceID)
	dev, ok := ps.devices[id]
	if !ok || !c.atURI(id, dev.URI, b.URI) {
		return nil
	}
	_, err := c.acquire(ctx, p, b, ps)
	return err
}

// renewHeld renews every Lease this converger holds, on a pass that could
// not read PMS.
func (c *Converger) renewHeld(ctx context.Context) {
	for id, h := range c.held {
		lease, err := c.Leases.Acquire(ctx, h.namespace, LeaseName(id), c.Identity, h.labels)
		if err != nil {
			c.log("renew a block's Lease while PMS cannot be read", "lease", LeaseName(id), "err", err)
			continue
		}
		if !lease.Held {
			delete(c.held, id)
		}
	}
}

// deviceDead is PMS's status for a device whose refresh failed.
const deviceDead = "dead"

// reviveEvery is how often a device that stays dead is asked about again.
const reviveEvery = time.Minute

// converge brings one block's device, DVR, channel map and guide into PMS.
func (c *Converger) converge(ctx context.Context, p Provider, b Block, ps *pass) error {
	id := strings.ToUpper(b.DeviceID)
	uri := b.URI
	if uri == "" {
		return fmt.Errorf("block %s has no URI yet: clustarr publishes status.blocks[].uri", b.Start)
	}
	lease, err := c.acquire(ctx, p, b, ps)
	if err != nil || !lease.Held {
		return err
	}

	if _, known := c.registered[id]; !known {
		var n registeredNote
		if json.Unmarshal([]byte(lease.Annotations[AnnotationRegistered]), &n) == nil && n.URI != "" {
			c.registered[id] = n
		}
	}
	dev, ok := ps.devices[id]
	if ok && !c.atURI(id, dev.URI, uri) {
		// The block's own device at a stale address (the link-local proxies'
		// before 2026-10-27, a renamed release): its DVRs and the device go,
		// then the block is registered at its URI. Registering beside it is
		// how duplicate rows arise.
		held := c.held[id]
		if err := c.remove(ctx, p, dev, ps); err != nil {
			return c.wait(p, b, "replace device "+dev.UUID+" at "+dev.URI, err)
		}
		c.held[id] = held
		delete(c.registered, id)
		c.note(ctx, p, id, "", savedHashes{}) // the old DVR's saves are no new DVR's
		c.record(p, ReasonReplaced, fmt.Sprintf("block %s: device %s was at %s; registering it at %s", b.Start, id, dev.URI, uri), false)
		ok = false
	}
	if !ok {
		if err := c.PMS.AddDevice(ctx, uri); err != nil && !errors.Is(err, plexapi.ErrConflict) {
			return fmt.Errorf("add device %s: %w", uri, err)
		}
		devices, err := c.PMS.Devices(ctx)
		if err != nil {
			return fmt.Errorf("list devices: %w", err)
		}
		ps.addDevices(devices)
		if dev, ok = ps.devices[id]; !ok {
			return fmt.Errorf("PMS lists no device %s after adding %s", id, uri)
		}
		delete(c.saved, id)
		c.record(p, ReasonProvisioned, fmt.Sprintf("block %s: registered device %s at %s", b.Start, dev.UUID, uri), false)
		if !sameURL(dev.URI, uri) {
			c.recordOnce("stored/"+id, p, ReasonStoredElsewhere,
				fmt.Sprintf("block %s: PMS lists device %s at %s, not %s as registered; it is kept as PMS stored it", b.Start, id, dev.URI, uri), true)
		}
		c.noteRegistered(ctx, p, id, registeredNote{URI: uri, Stored: dev.URI})
	}

	// A device PMS marked dead is asked about again: PMS never retries
	// one itself, and shows its DVR as "Device not found". On 2026-11-04
	// PMS refreshed the device seven seconds after the manager's tuner
	// began listening, before its first render served the device's path,
	// and Live TV stayed off until a discover by hand.
	//
	// The pass that finds it dead is not converged, so the next comes in
	// seconds rather than provisionEvery: PMS answers a discover whether or
	// not the device came back, and one sent before the tuner serves the
	// path leaves it dead. On 2026-11-10 (talos rev 231, the manager and
	// Plex restarted together) PMS marked the device dead again during the
	// discover at 07:57:48Z, the pass read as converged, and Live TV was off
	// until the next pass revived it at 08:08:27Z.
	if dev.Status == deviceDead {
		ps.deadDevice = true
		if c.now().Sub(c.revived[id]) >= reviveEvery {
			if err := c.PMS.DiscoverDevice(ctx, uri); err != nil {
				return fmt.Errorf("discover dead device %s again: %w", uri, err)
			}
			c.revived[id] = c.now()
			c.record(p, ReasonRevived, fmt.Sprintf("block %s: PMS had marked device %s dead; asked it to discover %s again", b.Start, dev.UUID, uri), true)
		}
	}

	var dvr plexapi.DVR
	if p.DVR != nil {
		dvr, err = c.sharedDVR(ctx, p, b, id, dev, ps)
	} else {
		dvr, err = c.blockDVR(ctx, p, b, id, uri, dev, ps)
	}
	if err != nil {
		return err
	}
	dev = ps.devices[id]

	s, ok := c.saved[id]
	if n := (savedNote{}); !ok && json.Unmarshal([]byte(lease.Annotations[AnnotationSaved]), &n) == nil && n.DVR == string(dvr.Key) {
		// What the previous holder saved, in this installation's PMS.
		s = savedHashes{lineup: n.Lineup, guide: n.Guide}
		c.saved[id] = s
	}
	if s.lineup != b.LineupHash {
		if err := c.idle(ctx, ps); err != nil {
			return c.wait(p, b, "save the channel map", err)
		}
		// A Plex block's map is the tuner's pairing (plexmap.json); an XMLTV
		// block's PMS pairs itself, each number with its own guide channel.
		var m []plexapi.ChannelMapping
		if b.Lineup != "" {
			m, err = c.plexMap(ctx, uri)
		} else {
			m, err = c.PMS.EPGChannelMap(ctx, dev.UUID, dvr.Lineup)
		}
		if err != nil {
			return fmt.Errorf("read the EPG channel map: %w", err)
		}
		if n := plexapi.MapBytes(m); n > plexapi.MaxChannelMapBytes {
			c.recordOnce("toolarge/"+id, p, ReasonChannelMapTooBig,
				fmt.Sprintf("block %s: the channel map of %d channels is %d bytes, over PMS's %d; not saved", b.Start, len(m), n, plexapi.MaxChannelMapBytes), true)
			return fmt.Errorf("%w: %d bytes", plexapi.ErrChannelMapTooLarge, n)
		}
		delete(c.told, "toolarge/"+id)
		if err := c.PMS.SaveChannelMap(ctx, string(dev.Key), m); err != nil {
			if errors.Is(err, plexapi.ErrEmptyChannelMap) {
				c.waiting(p, b, "save the channel map: PMS matched no channel yet")
				return errWaiting
			}
			return fmt.Errorf("save the channel map (%d channels): %w", len(m), err)
		}
		// The save rebuilds the guide (recorded), which reads the block's
		// guide as it is now: no reload follows it. A guide the managers
		// build is theirs: the load PMS starts is cancelled.
		ps.guideBusy = true
		if c.built(b) {
			c.cancelLoadsUntil[id] = c.now().Add(cancelLoadsFor)
			ps.guideBusy = false
		}
		s.lineup, s.guide = b.LineupHash, b.GuideHash
		if p.DVR != nil {
			// The save loaded the one DVR's guide, the whole lineup's.
			s.guide = p.DVR.GuideHash
			c.saved[groupKey(p)] = savedHashes{guide: p.DVR.GuideHash}
			if c.built(b) {
				c.cancelLoadsUntil[groupKey(p)] = c.now().Add(cancelLoadsFor)
			}
		}
		c.saved[id] = s
		c.note(ctx, p, id, dvr.Key, s)
		c.record(p, ReasonChannelMapSaved, fmt.Sprintf("block %s: saved the channel map: %d channels", b.Start, len(m)), false)
	}
	switch {
	case p.DVR != nil:
		if err := c.sharedGuide(ctx, p, b, id, dvr, s, ps); err != nil {
			return err
		}
	case b.Lineup != "":
		// Plex's own guide: nothing of clustarr's to reload. PMS's nightly
		// refresh (the RefreshEpgGuides butler task, which cluster-plex keeps
		// on for Live TV; incremental since the shim stopped timing its
		// whole-guide read out, 2026-11-04) extends it; the lease holder
		// reloads it whole only once it has run short.
		if c.CloudGuides != nil {
			c.cancelBuiltLoads(ctx, id, ps)
			c.CloudGuides.Want(dvr.UUID, b.Lineup, uri, b.LineupHash)
		} else if err := c.refreshCloudGuide(ctx, p, b, id, dvr, ps); err != nil {
			return err
		}
		if err := c.restoreMap(ctx, p, b, id, dev, dvr, uri, ps); err != nil {
			return err
		}
	case c.XMLTVGuides != nil:
		// clustarr's XMLTV, built by the managers (design §5.8). An empty
		// guide not yet asked for is PMS's to fill, as without the builder:
		// its first load is what pairs the channel map. Once asked, the
		// builder fills it, rebuilds it when its hash moves, and PMS's
		// loads of it are cancelled after a map save and refused at their
		// rename.
		//
		// In practice that reload is refused too: the next pass asks the
		// builder (an empty guide is reloaded once an emptyGuideRetry),
		// which names the DVR before a load of minutes ends, and a guide a
		// build installed is the managers' from the start. It stays for a
		// guide no build has filled, which the build the first ask starts
		// fills either way (reviewed 2026-11-10, left as it is).
		if !c.xmltvAsked[dvr.UUID] && c.emptyGuide(ctx, id, dvr) {
			if err := c.reloadEmpty(ctx, p, b, id, dvr, ps); err != nil {
				return err
			}
			break
		}
		c.cancelBuiltLoads(ctx, id, ps)
		c.xmltvAsked[dvr.UUID] = true
		c.XMLTVGuides.Want(dvr.UUID, uri+b.GuidePath, b.GuideHash)
	case b.GuideHash != "" && s.guide != b.GuideHash:
		if err := c.idle(ctx, ps); err != nil {
			return c.wait(p, b, "reload the guide", err)
		}
		if err := c.PMS.ReloadGuide(ctx, string(dvr.Key)); err != nil {
			return fmt.Errorf("reload the guide: %w", err)
		}
		ps.guideBusy = true
		s.guide = b.GuideHash
		c.saved[id] = s
		c.note(ctx, p, id, dvr.Key, s)
	case c.emptyGuide(ctx, id, dvr):
		if err := c.reloadEmpty(ctx, p, b, id, dvr, ps); err != nil {
			return err
		}
	}
	delete(c.told, "wait/"+id)
	return nil
}

// blockDVR is the DVR over b's device alone, created when it has none.
func (c *Converger) blockDVR(ctx context.Context, p Provider, b Block, id, uri string, dev plexapi.Device, ps *pass) (plexapi.DVR, error) {
	// A DVR over several devices is a provider's one DVR, which this one no
	// longer asks for: it goes, and each block gets its own again.
	var dvrs []plexapi.DVR
	for _, d := range ps.dvrsOf(dev.UUID) {
		if len(d.Devices) < 2 {
			dvrs = append(dvrs, d)
			continue
		}
		if err := c.idle(ctx, ps); err != nil {
			return plexapi.DVR{}, c.wait(p, b, "delete the shared DVR "+string(d.Key), err)
		}
		if err := c.deleteDVR(ctx, ps, d.Key); err != nil {
			return plexapi.DVR{}, fmt.Errorf("delete the shared DVR %s: %w", d.Key, err)
		}
		ps.orphan(d)
		ps.changed[p.key()] = p
		delete(c.saved, id)
		c.record(p, ReasonRemoved, fmt.Sprintf("block %s: deleted DVR %s, which held %d devices; the provider has a DVR a block", b.Start, d.Key, len(d.Devices)), false)
	}
	dev = ps.devices[id]
	if extra := dvrs[min(1, len(dvrs)):]; len(extra) > 0 {
		for _, d := range extra {
			if err := c.idle(ctx, ps); err != nil {
				return plexapi.DVR{}, c.wait(p, b, "delete duplicate DVRs", err)
			}
			if err := c.deleteDVR(ctx, ps, d.Key); err != nil {
				return plexapi.DVR{}, fmt.Errorf("delete duplicate DVR %s: %w", d.Key, err)
			}
			ps.changed[p.key()] = p
			c.record(p, ReasonRemoved, fmt.Sprintf("block %s: deleted duplicate DVR %s", b.Start, d.Key), false)
		}
	}
	var dvr plexapi.DVR
	if len(dvrs) > 0 {
		dvr = dvrs[0]
		delete(c.stale, id)
	} else {
		if dev.ParentID != 0 {
			if err := c.staleList(p, b, dev, ps); err != nil {
				return plexapi.DVR{}, err
			}
		}
		if err := c.idle(ctx, ps); err != nil {
			return plexapi.DVR{}, c.wait(p, b, "create the DVR", err)
		}
		lang := c.Language
		if lang == "" {
			lang = "eng"
		}
		lineup := b.Lineup
		if lineup == "" {
			lineup = plexapi.XMLTVLineup(uri+b.GuidePath, b.FriendlyName)
		}
		created, err := c.PMS.CreateDVR(ctx, lang, dev.UUID, lineup)
		if err != nil {
			return plexapi.DVR{}, fmt.Errorf("create DVR: %w", err)
		}
		ps.changed[p.key()] = p
		ps.guideBusy = true // creating a DVR loads its guide
		if created.Key == "" {
			all, err := c.PMS.DVRs(ctx)
			if err != nil {
				return plexapi.DVR{}, fmt.Errorf("list DVRs: %w", err)
			}
			ps.dvrs = all
			got := ps.dvrsOf(dev.UUID)
			if len(got) == 0 {
				return plexapi.DVR{}, errors.New("PMS lists no DVR on the device after creating one")
			}
			created = got[0]
		}
		dvr = created
		delete(c.saved, id)
		c.record(p, ReasonProvisioned, fmt.Sprintf("block %s: created DVR %s", b.Start, dvr.Key), false)
	}

	return dvr, nil
}

// sharedDVR is p's one DVR with b's device on it (Provider.DVR). A DVR of
// the device on any other guide is a block's own from before and is deleted;
// the DVR is created over the first device that needs it and every other is
// attached, which starts no load (rig, 2026-11-16). Each is one write, never
// while PMS loads a guide. Under the managers' builder the loads the create
// and the map saves start are cancelled: the whole lineup's load is half an
// hour, every write waits for it, and the guide is the builder's.
func (c *Converger) sharedDVR(ctx context.Context, p Provider, b Block, id string, dev plexapi.Device, ps *pass) (plexapi.DVR, error) {
	gk := groupKey(p)
	if c.XMLTVGuides != nil {
		c.cancelBuiltLoads(ctx, gk, ps)
		c.cancelOwnLoads(ctx, ps)
	}
	var shared *plexapi.DVR
	all := slices.Clone(ps.dvrs)
	slices.SortFunc(all, func(a, b plexapi.DVR) int { return compareKeys(string(a.Key), string(b.Key)) })
	for i := range all {
		if sameURL(lineupGuide(all[i].Lineup), p.DVR.GuideURI) {
			shared = &all[i]
			break
		}
	}
	on := false
	for _, d := range ps.dvrsOf(dev.UUID) {
		if shared != nil && d.Key == shared.Key {
			on = true
			continue
		}
		if err := c.idle(ctx, ps); err != nil {
			return plexapi.DVR{}, c.wait(p, b, "delete the block's own DVR "+string(d.Key), err)
		}
		if err := c.deleteDVR(ctx, ps, d.Key); err != nil {
			return plexapi.DVR{}, fmt.Errorf("delete the block's own DVR %s: %w", d.Key, err)
		}
		ps.orphan(d)
		ps.changed[p.key()] = p
		delete(c.saved, id)
		c.record(p, ReasonRemoved, fmt.Sprintf("block %s: deleted its own DVR %s; the provider's devices share one DVR", b.Start, d.Key), false)
	}
	dev = ps.devices[id]
	switch {
	case on:
		delete(c.stale, id)
		return *shared, nil
	case shared != nil:
		if err := c.idle(ctx, ps); err != nil {
			return plexapi.DVR{}, c.wait(p, b, "attach the device to DVR "+string(shared.Key), err)
		}
		if err := c.PMS.AttachDevice(ctx, string(shared.Key), string(dev.Key)); err != nil {
			return plexapi.DVR{}, fmt.Errorf("attach device %s to DVR %s: %w", id, shared.Key, err)
		}
		ps.attach(shared.Key, dev)
		ps.changed[p.key()] = p
		// A device just attached has no map, whatever the block's Lease
		// notes of a device this DVR held before it (a block that left
		// and came back): nothing is saved, here and for the next holder.
		c.saved[id] = savedHashes{}
		c.note(ctx, p, id, "", savedHashes{})
		delete(c.stale, id)
		c.record(p, ReasonProvisioned, fmt.Sprintf("block %s: attached device %s to DVR %s", b.Start, id, shared.Key), false)
		return *shared, nil
	}
	if dev.ParentID != 0 {
		if err := c.staleList(p, b, dev, ps); err != nil {
			return plexapi.DVR{}, err
		}
	}
	if err := c.idle(ctx, ps); err != nil {
		return plexapi.DVR{}, c.wait(p, b, "create the DVR", err)
	}
	lang := c.Language
	if lang == "" {
		lang = "eng"
	}
	created, err := c.PMS.CreateDVR(ctx, lang, dev.UUID, plexapi.XMLTVLineup(p.DVR.GuideURI, p.DVR.Title))
	if err != nil {
		return plexapi.DVR{}, fmt.Errorf("create DVR: %w", err)
	}
	ps.changed[p.key()] = p
	ps.guideBusy = true // creating a DVR loads its guide
	all, err = c.PMS.DVRs(ctx)
	if err != nil {
		return plexapi.DVR{}, fmt.Errorf("list DVRs: %w", err)
	}
	ps.dvrs = all
	if created.Key == "" {
		got := ps.dvrsOf(dev.UUID)
		if len(got) == 0 {
			return plexapi.DVR{}, errors.New("PMS lists no DVR on the device after creating one")
		}
		created = got[0]
	}
	if c.XMLTVGuides != nil {
		c.cancelLoadsUntil[gk] = c.now().Add(cancelLoadsFor)
	}
	delete(c.saved, id)
	delete(c.saved, gk)
	c.record(p, ReasonProvisioned, fmt.Sprintf("block %s: created DVR %s for every device of the provider", b.Start, created.Key), false)
	return created, nil
}

// orphan forgets, for the rest of the pass, that d's devices belong to it:
// PMS clears a deleted DVR's devices' parent.
func (ps *pass) orphan(d plexapi.DVR) {
	for _, dd := range d.Devices {
		id := deviceID(dd)
		if cur, ok := ps.devices[id]; ok && strconv.Itoa(cur.ParentID) == string(d.Key) {
			cur.ParentID = 0
			ps.devices[id] = cur
		}
	}
}

// attach records dev as on DVR key for the rest of the pass.
func (ps *pass) attach(key plexapi.Str, dev plexapi.Device) {
	for i := range ps.dvrs {
		if ps.dvrs[i].Key == key {
			ps.dvrs[i].Devices = append(slices.Clone(ps.dvrs[i].Devices), dev)
		}
	}
	if n, err := strconv.Atoi(string(key)); err == nil {
		dev.ParentID = n
		ps.devices[deviceID(dev)] = dev
	}
}

// sharedGuide keeps the one DVR's guide, once b's map is saved: the
// managers' builder is asked for the whole lineup's guide under its hash
// (the same ask from every block of the provider), else PMS reloads it once
// when that hash moves, whichever block's turn finds it moved. A block's own
// guide hash is not the DVR's.
func (c *Converger) sharedGuide(ctx context.Context, p Provider, b Block, id string, dvr plexapi.DVR, s savedHashes, ps *pass) error {
	gk, hash := groupKey(p), p.DVR.GuideHash
	if c.XMLTVGuides != nil {
		c.cancelBuiltLoads(ctx, id, ps)
		c.xmltvAsked[dvr.UUID] = true
		c.XMLTVGuides.Want(dvr.UUID, p.DVR.GuideURI, hash)
		c.reopen(ctx, p, dvr, ps)
		return nil
	}
	g, known := c.saved[gk]
	if !known && s.guide == hash {
		g.guide = hash // what a block's Lease notes the DVR's guide was loaded at
		c.saved[gk] = g
	}
	switch {
	case hash != "" && g.guide != hash:
		if err := c.idle(ctx, ps); err != nil {
			return c.wait(p, b, "reload the guide", err)
		}
		if err := c.PMS.ReloadGuide(ctx, string(dvr.Key)); err != nil {
			return fmt.Errorf("reload the guide: %w", err)
		}
		ps.guideBusy = true
		g.guide = hash
		c.saved[gk] = g
	case c.emptyGuide(ctx, gk, dvr):
		return c.reloadEmpty(ctx, p, b, gk, dvr, ps)
	}
	if s.guide != hash {
		s.guide = hash
		c.saved[id] = s
		c.note(ctx, p, id, dvr.Key, s)
	}
	return nil
}

// cancelOwnLoads cancels the guide loads PMS runs on its own account, at
// its start and nightly, when every DVR it has is a provider's one DVR on a
// guide the managers build: such a load is the whole lineup's, half an hour
// at a core on a small server (2026-11-16: Plex stopped answering under
// it), for a file whose rename is refused. PMS's activities do not say
// whose guide a load is, so with any other DVR in PMS nothing is cancelled
// outside a save's window (cancelBuiltLoads). Once a pass.
func (c *Converger) cancelOwnLoads(ctx context.Context, ps *pass) {
	if ps.ownLoads || c.XMLTVGuides == nil || len(ps.dvrs) == 0 {
		return
	}
	ps.ownLoads = true
	if !onlyBuiltDVRs(ps.dvrs, ps.converging) {
		return
	}
	acts, err := c.PMS.Activities(ctx)
	if err != nil {
		return
	}
	for _, a := range acts {
		if a.Type != plexapi.ActivityGuideLoad {
			continue
		}
		if err := c.PMS.CancelActivity(ctx, a.UUID); err != nil {
			c.log("Live TV: cancel PMS's own load of a guide the managers build", "activity", a.UUID, "err", err)
			continue
		}
		c.log("Live TV: cancelled PMS's own load of a guide the managers build", "activity", a.UUID)
	}
}

// onlyBuiltDVRs is whether every one of dvrs, of which there is at least
// one, is a converging provider's one DVR (Provider.DVR) on a guide the
// managers build: PMS's activities do not say whose guide a load is, so
// only then is any load PMS runs of its own a load of a built guide.
func onlyBuiltDVRs(dvrs []plexapi.DVR, converging []Provider) bool {
	if len(dvrs) == 0 {
		return false
	}
	for _, d := range dvrs {
		guide, ours := lineupGuide(d.Lineup), false
		for _, p := range converging {
			if p.DVR != nil && sameURL(guide, p.DVR.GuideURI) {
				ours = true
			}
		}
		if !ours {
			return false
		}
	}
	return true
}

// reopen has this pod's PMS restarted when it serves nothing of a one DVR's
// built guide. PMS decides where a guide is read from as it opens it, and
// opens a new DVR's before the first build exists; the load whose end would
// have it open the guide again is cancelled (sharedDVR), so it would serve
// the empty file for good (talos, 2026-11-16: 132,893 airings built, an
// empty grid until a restart by hand). Asked once every device's map is
// saved and the build holds airings past now, once a pass and once per
// start of PMS, until PMS is seen to serve the guide.
func (c *Converger) reopen(ctx context.Context, p Provider, dvr plexapi.DVR, ps *pass) {
	if c.served[dvr.UUID] || ps.reopened[dvr.UUID] || c.GuideHorizon == nil || dvr.UUID == "" {
		return
	}
	if ps.reopened == nil {
		ps.reopened = map[string]bool{}
	}
	ps.reopened[dvr.UUID] = true
	for _, b := range p.Blocks {
		id := strings.ToUpper(b.DeviceID)
		if id == "" {
			continue
		}
		dev, ok := ps.devices[id]
		if !ok || strconv.Itoa(dev.ParentID) != string(dvr.Key) || c.saved[id].lineup != b.LineupHash {
			// The DVR is still being put together, by a later block of this
			// very pass perhaps: the next pass comes soon. On talos
			// (2026-11-16) the pass that saved the last map asked here at its
			// first block, read as converged, and the guide stayed empty for
			// a provisioning period.
			ps.unserved = true
			return
		}
	}
	var started time.Time
	if c.PMSStarted != nil {
		started = c.PMSStarted()
	}
	asked, was := c.reopenAsked[dvr.UUID]
	horizon, err := c.GuideHorizon(ctx, dvr.UUID)
	if err != nil {
		// A build swapping its schema in answers an error for a moment
		// (rig, 2026-11-16: that pass read as converged, and the guide
		// stayed empty for a provisioning period). Asked again soon.
		c.log("Live TV: read how far a built guide reaches", "dvr", dvr.Key, "err", err)
		ps.unserved = !was
		return
	}
	if !horizon.After(c.now()) {
		ps.unserved = !was // not built yet: soon
		return
	}
	epg := dvr.EPGIdentifier
	if epg == "" {
		epg = "tv.plex.providers.epg.xmltv:" + string(dvr.Key)
	}
	serves, err := c.PMS.GuideServes(ctx, epg, c.now())
	if err != nil {
		c.log("Live TV: ask PMS what it serves of a built guide", "dvr", dvr.Key, "err", err)
		return
	}
	if serves {
		c.served[dvr.UUID] = true
		return
	}
	switch {
	case was && !started.After(asked):
		ps.unserved = true // the restart asked for is under way
		return
	case was:
		// PMS has started since and still serves nothing: not a guide it
		// opened too early. Said once, and left.
		c.served[dvr.UUID] = true
		c.record(p, ReasonGuideReopened, fmt.Sprintf("DVR %s: PMS still serves nothing of its built guide after its restart; not restarting it again", dvr.Key), true)
		return
	}
	c.reopenAsked[dvr.UUID] = c.now()
	ps.restartSelf, ps.unserved = true, true
	c.record(p, ReasonGuideReopened, fmt.Sprintf("DVR %s: PMS serves nothing of its built guide, which it opened before the build; restarting this pod's Plex to open it", dvr.Key), true)
}

// built is whether b's guide is built by the managers rather than loaded by
// PMS: a cloud block's under CloudGuides, an XMLTV block's under
// XMLTVGuides.
func (c *Converger) built(b Block) bool {
	if b.Lineup != "" {
		return c.CloudGuides != nil
	}
	return c.XMLTVGuides != nil
}

// reloadEmpty has PMS reload a guide that holds no airings, once an
// emptyGuideRetry.
func (c *Converger) reloadEmpty(ctx context.Context, p Provider, b Block, id string, dvr plexapi.DVR, ps *pass) error {
	if err := c.idle(ctx, ps); err != nil {
		return c.wait(p, b, "reload the empty guide", err)
	}
	if err := c.PMS.ReloadGuide(ctx, string(dvr.Key)); err != nil {
		return fmt.Errorf("reload the empty guide: %w", err)
	}
	ps.guideBusy = true
	c.emptyReloaded[id] = c.now()
	c.log("Live TV: reloaded a guide that held no airings", "block", b.Start, "dvr", dvr.Key)
	return nil
}

// restoreMap saves a Plex block's channel map again when PMS has replaced
// it with a pairing of its own, which it does at the end of a guide load
// that failed (2026-11-04: every cloud load failed on the shim's FTS
// block, and PMS put NBC on CNBC 355). The map is read back from the
// device (plexapi.Client.Device) when the DVR's refreshedAt has moved since
// the last look, else every mapCheckEvery, never while PMS loads a guide;
// a channel the tuner pairs that PMS maps elsewhere, or not at all, or a
// channel PMS enabled that the tuner does not pair, is a replaced map. A
// save starts a whole load, so one is made at most every mapRestoreEvery
// per device, and a map still replaced within that is recorded once.
func (c *Converger) restoreMap(ctx context.Context, p Provider, b Block, id string, dev plexapi.Device, dvr plexapi.DVR, uri string, ps *pass) error {
	if ps.guideBusy || dvr.Key == "" {
		return nil
	}
	last, seen := c.mapChecked[id]
	if seen && last.refreshedAt == dvr.RefreshedAt && c.now().Sub(last.at) < mapCheckEvery {
		return nil
	}
	if err := c.idle(ctx, ps); err != nil {
		if errors.Is(err, errWaiting) {
			return nil // read back once the load ends
		}
		return err
	}
	have, err := c.PMS.Device(ctx, string(dev.Key))
	if err != nil {
		return fmt.Errorf("read device %s's channel map: %w", dev.UUID, err)
	}
	want, err := c.plexMap(ctx, uri)
	if err != nil {
		return fmt.Errorf("read the tuner's channel map: %w", err)
	}
	c.mapChecked[id] = mapCheck{at: c.now(), refreshedAt: dvr.RefreshedAt}
	missing, changed, extra := mapDifference(want, have.ChannelMappings)
	if missing+changed+extra == 0 {
		delete(c.told, "restore/"+id)
		return nil
	}
	what := fmt.Sprintf("block %s: PMS's map of device %s differs from the tuner's pairing: %d channels paired elsewhere, %d missing, %d PMS added",
		b.Start, dev.UUID, changed, missing, extra)
	if at, ok := c.mapRestored[id]; ok && c.now().Sub(at) < mapRestoreEvery {
		c.recordOnce("restore/"+id, p, ReasonChannelMapRestored, what+"; saved again within the hour, so not again yet", true)
		return nil
	}
	if n := plexapi.MapBytes(want); n > plexapi.MaxChannelMapBytes {
		return nil // reported by the save path
	}
	if err := c.PMS.SaveChannelMap(ctx, string(dev.Key), want); err != nil {
		if errors.Is(err, plexapi.ErrEmptyChannelMap) {
			return nil
		}
		return fmt.Errorf("save the channel map again (%d channels): %w", len(want), err)
	}
	ps.guideBusy = true // the save rebuilds the guide
	if c.CloudGuides != nil {
		c.cancelLoadsUntil[id] = c.now().Add(cancelLoadsFor)
		ps.guideBusy = false
	}
	c.mapRestored[id] = c.now()
	delete(c.told, "restore/"+id)
	c.record(p, ReasonChannelMapRestored, what+"; saved the tuner's map again", true)
	return nil
}

// mapDifference compares the tuner's pairing want with the map PMS holds,
// have: channels want pairs that have lacks (missing) or pairs with another
// lineup channel (changed), and channels have enables that want does not
// pair (extra). A disabled entry of have is no pairing.
func mapDifference(want, have []plexapi.ChannelMapping) (missing, changed, extra int) {
	got := make(map[string]string, len(have))
	for _, m := range have {
		if m.Enabled != "" && m.Enabled != "1" {
			continue
		}
		got[m.DeviceIdentifier] = m.LineupIdentifier
	}
	wanted := make(map[string]bool, len(want))
	for _, m := range want {
		wanted[m.DeviceIdentifier] = true
		lineup, ok := got[m.DeviceIdentifier]
		switch {
		case !ok:
			missing++
		case lineup != m.LineupIdentifier:
			changed++
		}
	}
	for device := range got {
		if !wanted[device] {
			extra++
		}
	}
	return missing, changed, extra
}

// refreshCloudGuide reloads a Plex cloud lineup's guide whole once it runs
// short: in the CloudRefresh window, when the guide's horizon
// (GuideHorizon) is under cloudHorizonFloor away, so PMS's own nightly
// refresh has not extended it for a week. Never while PMS loads a guide,
// nor while a recording or a Live TV session runs (an ActivityGrab), which
// waits for the next pass and is recorded once. A whole load follows, as a
// saved map's does (about 30 min for 233 channels), and the ask is
// remembered for emptyGuideRetry, since the horizon moves only when the
// load ends. PMS moves the DVR's refreshedAt at the end of any refresh, a
// cancelled or failed one too (2026-11-04: a cancel mid-chunk left 165
// channels without two days of airings and refreshedAt moved anyway), so
// it says a refresh ended, not that the guide is whole; the horizon is
// the measure.
func (c *Converger) refreshCloudGuide(ctx context.Context, p Provider, b Block, id string, dvr plexapi.DVR, ps *pass) error {
	now := c.now().UTC()
	if c.GuideHorizon == nil || dvr.UUID == "" || !inWindow(now.Hour(), c.CloudRefresh) {
		return nil
	}
	if at, ok := c.cloudReloaded[id]; ok && now.Sub(at) < emptyGuideRetry {
		return nil
	}
	horizon, err := c.GuideHorizon(ctx, dvr.UUID)
	if err != nil {
		c.log("Live TV: could not read how far a guide reaches", "dvr", dvr.Key, "err", err)
		return nil
	}
	if horizon.Sub(now) >= cloudHorizonFloor {
		return nil
	}
	if err := c.idle(ctx, ps); err != nil {
		return c.wait(p, b, "reload the guide that runs short", err)
	}
	grabbing, err := c.grabbing(ctx)
	if err != nil {
		return err
	}
	if grabbing {
		c.recordOnce("refresh/"+id, p, ReasonRefreshWaiting,
			fmt.Sprintf("block %s: the guide runs short; its reload waits for a recording or Live TV session to end", b.Start), false)
		return nil
	}
	if err := c.PMS.ReloadGuide(ctx, string(dvr.Key)); err != nil {
		return fmt.Errorf("reload the guide that runs short: %w", err)
	}
	ps.guideBusy = true
	c.cloudReloaded[id] = now
	delete(c.told, "refresh/"+id)
	reach := "no airings"
	if !horizon.IsZero() {
		reach = "reaches " + horizon.UTC().Format("2006-01-02 15:04") + "Z"
	}
	c.record(p, ReasonGuideRefreshed,
		fmt.Sprintf("block %s: the guide of DVR %s %s; reloading it whole, since PMS's nightly refresh has not extended it", b.Start, dvr.Key, reach), false)
	return nil
}

// inWindow is whether hour h (0-23) lies in the window [start, end) of
// w, which may wrap midnight (23-2 is 23, 0 and 1); an empty window
// (start == end) holds no hour.
func inWindow(h int, w [2]int) bool {
	start, end := w[0], w[1]
	switch {
	case start == end:
		return false
	case start < end:
		return h >= start && h < end
	default:
		return h >= start || h < end
	}
}

// grabbing is whether PMS is recording or serving a Live TV session. It
// reads this pod's PMS alone, which is every PMS there is: Live TV holds the
// deployment to one Plex pod (cmd/manager's liveTVNeedsOnePod). Several pods
// would each need reading here, and before every delete, save and reload
// that waits on a guide load.
func (c *Converger) grabbing(ctx context.Context) (bool, error) {
	acts, err := c.PMS.Activities(ctx)
	if err != nil {
		return false, fmt.Errorf("list activities: %w", err)
	}
	for _, a := range acts {
		if a.Type == plexapi.ActivityGrab {
			return true, nil
		}
	}
	return false, nil
}

// cancelLoadsFor is how long after a map save of a built guide the
// converger cancels the whole load PMS starts for it: PMS starts the load
// within a pass or two of the save.
const cancelLoadsFor = 5 * time.Minute

// cancelBuiltLoads cancels PMS's guide loads while a built guide's map save
// is recent. A load writes its own file, which nobody copies in for a built
// guide (cmd/manager's loadsNotOurs), so it is only half an hour at a core.
// PMS's activities do not say whose guide a load is, so the cancel takes
// every load PMS runs: while a block this converger holds, of any provider
// the pass converges, has a DVR whose channel map is not saved yet
// (mapsPending), nothing is cancelled, since that DVR's first load is what
// pairs its map (an XMLTV block's: the 14 category DVRs of the custom
// guides' cutover are made one after another, and another provider's DVR
// may be made inside this one's window). Its rename is refused all the
// same, so only PMS's work is spent.
func (c *Converger) cancelBuiltLoads(ctx context.Context, id string, ps *pass) {
	until, ok := c.cancelLoadsUntil[id]
	if !ok {
		return
	}
	if c.now().After(until) {
		delete(c.cancelLoadsUntil, id)
		return
	}
	if c.mapsPending(ps) {
		return
	}
	acts, err := c.PMS.Activities(ctx)
	if err != nil {
		return
	}
	for _, a := range acts {
		if a.Type != plexapi.ActivityGuideLoad {
			continue
		}
		if err := c.PMS.CancelActivity(ctx, a.UUID); err != nil {
			c.log("Live TV: cancel PMS's load of a guide the managers build", "activity", a.UUID, "err", err)
			continue
		}
		c.log("Live TV: cancelled PMS's load of a guide the managers build", "activity", a.UUID)
	}
}

// mapsPending reports whether a block this converger holds, of a provider
// the pass converges, has no DVR in PMS yet, or a channel map not saved for
// its lineup hash.
func (c *Converger) mapsPending(ps *pass) bool {
	for _, p := range ps.converging {
		if p.DVR != nil {
			continue // one DVR's maps are paired without a load of PMS's
		}
		for _, b := range p.Blocks {
			id := strings.ToUpper(b.DeviceID)
			if _, held := c.held[id]; !held {
				continue
			}
			dev, ok := ps.devices[id]
			if !ok || len(ps.dvrsOf(dev.UUID)) == 0 || c.saved[id].lineup != b.LineupHash {
				return true
			}
		}
	}
	return false
}

// maxPlexMapBytes caps the tuner's plexmap.json: a block's map is under
// 32 KiB of query, its JSON a few times that.
const maxPlexMapBytes = 1 << 20

// plexMap reads a Plex block's channel map from the tuner, at its URI.
func (c *Converger) plexMap(ctx context.Context, uri string) ([]plexapi.ChannelMapping, error) {
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri+"/plexmap.json", nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s/plexmap.json: %w", uri, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s/plexmap.json: status %d", uri, resp.StatusCode)
	}
	var m []plexapi.ChannelMapping
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPlexMapBytes)).Decode(&m); err != nil {
		return nil, fmt.Errorf("decode %s/plexmap.json: %w", uri, err)
	}
	return m, nil
}

// emptyGuide is whether a DVR's guide holds no airings and was not reloaded
// for being empty within the last emptyGuideRetry.
func (c *Converger) emptyGuide(ctx context.Context, id string, dvr plexapi.DVR) bool {
	if c.GuideEmpty == nil || dvr.UUID == "" {
		return false
	}
	if at, ok := c.emptyReloaded[id]; ok && c.now().Sub(at) < emptyGuideRetry {
		return false
	}
	empty, err := c.GuideEmpty(ctx, dvr.UUID)
	if err != nil {
		c.log("Live TV: could not tell whether a guide is empty", "dvr", dvr.Key, "err", err)
		return false
	}
	return empty
}

// staleList holds back a DVR for a device the database already ties to one
// this PMS does not list. Each PMS reads its DVRs once, at its start
// (recorded), so its list predates a DVR another pod made, and a new one
// would be a duplicate. It asks once for this pod's PMS to restart; a
// parentID still unlisted after the restart names a DVR that is gone, and
// the DVR is created.
func (c *Converger) staleList(p Provider, b Block, dev plexapi.Device, ps *pass) error {
	id := strings.ToUpper(b.DeviceID)
	st, asked := c.stale[id]
	if !asked || st.parent != dev.ParentID {
		c.stale[id] = staleDVR{parent: dev.ParentID, at: time.Now()}
		ps.restartSelf = true
		c.record(p, ReasonDVRListStale, fmt.Sprintf("block %s: device %s belongs to DVR %d, which this Plex does not list yet; restarting this pod's Plex to read it rather than creating a second DVR", b.Start, id, dev.ParentID), true)
		return errWaiting
	}
	var started time.Time
	if c.PMSStarted != nil {
		started = c.PMSStarted()
	}
	if !started.After(st.at) {
		return errWaiting
	}
	delete(c.stale, id)
	c.log("a device's DVR is still unlisted after this PMS restarted; creating one", "device", dev.UUID, "parentID", dev.ParentID)
	return nil
}

// note records on the block's Lease what is saved, so the next holder does
// not save it again. A failure costs one save and reload, so it is logged.
func (c *Converger) note(ctx context.Context, p Provider, id string, dvr plexapi.Str, s savedHashes) {
	v, _ := json.Marshal(savedNote{DVR: string(dvr), Lineup: s.lineup, Guide: s.guide})
	if err := c.Leases.Annotate(ctx, p.Namespace, LeaseName(id), c.Identity, map[string]string{AnnotationSaved: string(v)}); err != nil {
		c.log("note the saved channel map on the block's Lease; the next holder saves it again", "lease", LeaseName(id), "err", err)
	}
}

// atURI is whether a device PMS lists at devURI is block id's at uri: at
// uri itself, or where PMS stored it when this installation registered it
// there (AnnotationRegistered).
func (c *Converger) atURI(id, devURI, uri string) bool {
	if sameURL(devURI, uri) {
		return true
	}
	n, ok := c.registered[id]
	return ok && n.URI == uri && sameURL(n.Stored, devURI)
}

// noteRegistered records where block id's device was registered and where
// PMS lists it, in memory and on the block's Lease, so neither this
// converger nor the next holder replaces it as stale.
func (c *Converger) noteRegistered(ctx context.Context, p Provider, id string, n registeredNote) {
	c.registered[id] = n
	v, _ := json.Marshal(n)
	if err := c.Leases.Annotate(ctx, p.Namespace, LeaseName(id), c.Identity, map[string]string{AnnotationRegistered: string(v)}); err != nil {
		c.log("note the registered device on the block's Lease", "lease", LeaseName(id), "err", err)
	}
}

// waiting records, once per step, that a guide load postponed it.
func (c *Converger) waiting(p Provider, b Block, what string) {
	c.recordOnce("wait/"+strings.ToUpper(b.DeviceID), p, ReasonWaitingForGuide,
		fmt.Sprintf("block %s: PMS is loading a guide; will %s once it ends", b.Start, what), false)
}

// wait passes on idle's err, recording the step a guide load postponed.
func (c *Converger) wait(p Provider, b Block, what string, err error) error {
	if errors.Is(err, errWaiting) {
		c.waiting(p, b, what)
	}
	return err
}

// deleteDVR deletes a DVR, a 404 counting as done: a PMS whose DVR list
// predates another pod's delete still lists the DVR.
func (c *Converger) deleteDVR(ctx context.Context, ps *pass, key plexapi.Str) error {
	if err := c.PMS.DeleteDVR(ctx, string(key)); err != nil && !errors.Is(err, plexapi.ErrNotFound) {
		return err
	}
	ps.dropDVR(key)
	return nil
}

// remove deletes a managed device, unless a guide is loading: first each
// DVR that holds it alone, and from a DVR other devices share (a provider's
// one DVR) the device is only detached. Deleting that DVR took every
// block's Live TV and the recording rules with one block (rig, 2026-11-16:
// a category that loses its last channel).
func (c *Converger) remove(ctx context.Context, p Provider, dev plexapi.Device, ps *pass) error {
	for _, d := range ps.dvrsOf(dev.UUID) {
		if err := c.idle(ctx, ps); err != nil {
			return err
		}
		if len(d.Devices) > 1 {
			if err := c.PMS.DetachDevice(ctx, string(d.Key), string(dev.Key)); err != nil && !errors.Is(err, plexapi.ErrNotFound) {
				return fmt.Errorf("detach device %s from DVR %s: %w", dev.Key, d.Key, err)
			}
			ps.detach(d.Key, dev)
		} else if err := c.deleteDVR(ctx, ps, d.Key); err != nil {
			return fmt.Errorf("delete DVR %s: %w", d.Key, err)
		}
		ps.changed[p.key()] = p
	}
	if err := c.idle(ctx, ps); err != nil {
		return err
	}
	if err := c.PMS.DeleteDevice(ctx, string(dev.Key)); err != nil && !errors.Is(err, plexapi.ErrNotFound) {
		return fmt.Errorf("delete device %s: %w", dev.Key, err)
	}
	id := deviceID(dev)
	delete(ps.devices, id)
	delete(c.saved, id)
	delete(c.held, id)
	delete(c.registered, id)
	c.log("deleted the device of a block no provider names, and the DVRs it alone was on", "device", dev.UUID, "uri", dev.URI)
	return nil
}

// detach records dev as off DVR key for the rest of the pass.
func (ps *pass) detach(key plexapi.Str, dev plexapi.Device) {
	for i := range ps.dvrs {
		if ps.dvrs[i].Key == key {
			ps.dvrs[i].Devices = slices.DeleteFunc(slices.Clone(ps.dvrs[i].Devices), func(d plexapi.Device) bool { return d.UUID == dev.UUID })
		}
	}
}

// dropDVR forgets a DVR this pass deleted, so no later step of the pass
// deletes it again.
func (ps *pass) dropDVR(key plexapi.Str) {
	ps.dvrs = slices.DeleteFunc(ps.dvrs, func(d plexapi.DVR) bool { return d.Key == key })
}

func (ps *pass) addDevices(devices []plexapi.Device) {
	for _, d := range devices {
		if id := deviceID(d); id != "" {
			ps.devices[id] = d
		}
	}
}

// dvrsOf is the DVRs over device uuid, lowest key first.
func (ps *pass) dvrsOf(uuid string) []plexapi.DVR {
	var out []plexapi.DVR
	for _, d := range ps.dvrs {
		for _, dev := range d.Devices {
			if dev.UUID == uuid {
				out = append(out, d)
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b plexapi.DVR) int { return compareKeys(string(a.Key), string(b.Key)) })
	return out
}

// ghosts are DVRs whose XMLTV guide is under a livetv Service's /hdhr/ but
// which list no device PMS has: a row PMS kept after its device went
// (recorded).
func (ps *pass) ghosts(managed func(uri string) bool) []plexapi.DVR {
	var out []plexapi.DVR
	for _, d := range ps.dvrs {
		if !managed(lineupGuide(d.Lineup)) {
			continue
		}
		onDevice := false
		for _, dev := range d.Devices {
			if _, ok := ps.devices[deviceID(dev)]; ok {
				onDevice = true
			}
		}
		if !onDevice {
			out = append(out, d)
		}
	}
	return out
}

// lineupGuide is an XMLTV lineup id's guide URL; "" for any other lineup.
func lineupGuide(lineup string) string {
	rest, ok := strings.CutPrefix(lineup, "lineup://tv.plex.providers.epg.xmltv/")
	if !ok {
		return ""
	}
	if dec, err := url.QueryUnescape(rest); err == nil {
		rest = dec
	}
	rest, _, _ = strings.Cut(rest, "#")
	return rest
}

// underService is whether uri is a device or guide under the /hdhr/ of a
// livetv Service a live provider has named: clustarr's, wherever the device
// id is.
func (c *Converger) underService(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil || !strings.HasPrefix(u.Path, "/hdhr/") {
		return false
	}
	for a := range c.addresses {
		if sameHost(u, a) {
			return true
		}
	}
	return false
}

// deviceID is an HDHomeRun device's id, from its identifier; "" for any
// other kind of device.
func deviceID(d plexapi.Device) string {
	if id, ok := strings.CutPrefix(d.UUID, deviceIDPrefix); ok && id != "" {
		return strings.ToUpper(id)
	}
	return ""
}

// sameURL compares two device URIs as PMS may store them: scheme, host
// (case-insensitive), port with 80 or 443 implied by the scheme, and path
// with a trailing slash trimmed.
func sameURL(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	return ua.Scheme == ub.Scheme && strings.EqualFold(ua.Hostname(), ub.Hostname()) && portOf(ua) == portOf(ub) &&
		strings.TrimSuffix(ua.Path, "/") == strings.TrimSuffix(ub.Path, "/")
}

// sameHost is whether u is at address, a host:port as status.address names
// it, the port implied by u's scheme when u names none.
func sameHost(u *url.URL, address string) bool {
	a, err := url.Parse("http://" + address)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), a.Hostname()) && portOf(u) == portOf(a)
}

// portOf is u's port, else its scheme's.
func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func compareKeys(a, b string) int {
	ai, aerr := strconv.Atoi(a)
	bi, berr := strconv.Atoi(b)
	if aerr == nil && berr == nil {
		return ai - bi
	}
	return strings.Compare(a, b)
}

// compareNumbers orders channel numbers as clustarr's
// xmltv.CompareNumbers does: "9" < "9.2" < "10".
func compareNumbers(a, b string) int {
	am, an := splitNumber(a)
	bm, bn := splitNumber(b)
	if am != bm {
		return cmp.Compare(am, bm)
	}
	if an != bn {
		return cmp.Compare(an, bn)
	}
	return strings.Compare(a, b)
}

func splitNumber(s string) (major, minor int) {
	ma, mi, _ := strings.Cut(s, ".")
	major, _ = strconv.Atoi(ma)
	minor, _ = strconv.Atoi(mi)
	return major, minor
}
