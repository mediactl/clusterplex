package plexproject

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"
)

// A dry run (the pushed library's `?dryRun=true`): what Apply would do for
// a change, read from Plex's rows and written nowhere.
//
// It is a plan, not Apply run and rolled back. A rolled-back Apply would
// still take row locks on the live library, burn ids from Plex's sequences,
// read the file for its streaming flag and have no way to say what it
// decided; the plan runs in a transaction the database itself holds
// read-only (SET TRANSACTION READ ONLY, the first statement), so a write
// anywhere in it is an error, not a promise. It repeats Apply's decisions
// with the same helpers ([findMedia], [locate], [keyedGUID]); the tests run
// each plan against the real Apply that follows it.
//
// Not planned, since none of them moves an item, a media row, its streams
// or a refresh: the folder rows, the labels, the sidecars' streams, the
// markers, and the languages the seeder fixes on streams it keeps.

// The states of a plan's item, node, media row and streams.
const (
	PlanMatched  = "matched"  // an existing row
	PlanNew      = "new"      // no row: Apply inserts one
	PlanMoved    = "moved"    // the file's row is on another item than the change names
	PlanSame     = "same"     // the media row the file's stamp names
	PlanAdopted  = "adopted"  // a row of Plex's scanner at the path, which Apply stamps
	PlanKept     = "kept"     // the row's streams stay
	PlanReplaced = "replaced" // the row's streams are the probe's
	PlanRekeyed  = "rekeyed"  // a node's row takes another guid or edition
	PlanRevived  = "revived"  // a node's row is in the trash and comes back
)

// NodePlan is one node of the chain.
type NodePlan struct {
	Type string `json:"type"`
	// State is matched, new, rekeyed (the row's guid or edition changes,
	// and the watched state keyed by it moves) or revived.
	State string `json:"state"`
	// ID is the row found; zero for a new one. GUID is the row's guid now.
	ID   int64  `json:"id,omitempty"`
	GUID string `json:"guid,omitempty"`
}

// ItemPlan is the item the change lands on.
type ItemPlan struct {
	// State is matched (an existing row, whatever its guid says), new, or
	// moved: the file's own row is on another item than the chain names.
	State string `json:"state"`
	// ID is the leaf row the media hangs off, zero if new; From the item
	// the file's row is on now when moved.
	ID    int64      `json:"id,omitempty"`
	From  int64      `json:"from,omitempty"`
	Chain []NodePlan `json:"chain"`
}

// MediaPlan is the media row.
type MediaPlan struct {
	// State is same (found by its stamp), adopted (a stamp-less row of
	// Plex's scanner at the path) or new.
	State string `json:"state"`
	ID    int64  `json:"id,omitempty"`
	// PathChanges says the row's part names another file.
	PathChanges bool `json:"pathChanges,omitempty"`
}

// StreamsPlan says whether the row's streams are replaced.
type StreamsPlan struct {
	// State is kept or replaced; Why says what replaces them: a new row,
	// an adopted one, a probe hash that moved, or an older row format.
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
}

// StampPlan is the row's stamps: Changes when any value differs.
type StampPlan struct {
	Changes     bool   `json:"changes"`
	SeedKeyFrom string `json:"seedKeyFrom,omitempty"`
	SeedKeyTo   string `json:"seedKeyTo"`
	ItemKeyFrom string `json:"itemKeyFrom,omitempty"`
	ItemKeyTo   string `json:"itemKeyTo"`
	// ProbeHashFrom is the hash on the row now.
	ProbeHashFrom string `json:"probeHashFrom,omitempty"`
	ProbeHashTo   string `json:"probeHashTo,omitempty"`
}

// ChangePlan is what Apply would do for one change.
type ChangePlan struct {
	UID string `json:"uid"`
	// Current says the row is already at the change's seed key, item key and
	// seed version: Apply writes nothing.
	Current bool        `json:"current"`
	Item    ItemPlan    `json:"item"`
	Media   MediaPlan   `json:"media"`
	Streams StreamsPlan `json:"streams"`
	Stamp   StampPlan   `json:"stamp"`
	// Refresh says Plex would be asked to refresh something; RefreshItems
	// is how many rows (a new row's count included).
	Refresh      bool `json:"refresh"`
	RefreshItems int  `json:"refreshItems"`
	// Deletes: the media row retired from the item the file leaves, the
	// items trashed because it was their last, and the superseded media
	// rows removed outright.
	RetiresMedia      bool `json:"retiresMedia"`
	TrashesItems      int  `json:"trashesItems"`
	RemovesSuperseded int  `json:"removesSuperseded"`
}

// Plan says what Apply would do for c in the section, and writes nothing.
func (p *Projector) Plan(ctx context.Context, section, location int64, c Change) (ChangePlan, error) {
	out := ChangePlan{UID: c.UID, Item: ItemPlan{Chain: []NodePlan{}}}
	if len(c.Item.Chain) == 0 {
		return out, fmt.Errorf("%w: %s", ErrNoItem, c.UID)
	}
	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET TRANSACTION READ ONLY`); err != nil {
		return out, err
	}
	f, have, err := findMedia(ctx, tx, section, c.UID, c.PlexPath, c.Item.guids())
	if err != nil {
		return out, fmt.Errorf("plexproject: find %s: %w", c.UID, err)
	}
	seeded := c.seedable()
	out.Stamp = StampPlan{SeedKeyTo: c.SeedKey, ItemKeyTo: c.Item.Key()}
	if have {
		out.Stamp.SeedKeyFrom, out.Stamp.ItemKeyFrom, out.Stamp.ProbeHashFrom = f.seedKey, f.itemKey, f.probeHash
	}
	if seeded {
		out.Stamp.ProbeHashTo = c.Input.ProbeHash
	}
	if have && !f.adopted && c.current(f.seedKey, f.itemKey, f.seedVersion) {
		out.Current = true
		out.Item.State, out.Item.ID = PlanMatched, f.item
		out.Media = MediaPlan{State: PlanSame, ID: f.media}
		out.Streams = StreamsPlan{State: PlanKept}
		return out, nil
	}

	chain := c.Item
	if have && f.itemUID != "" && f.itemUID == chain.leafUID() {
		chain.hint = f.item
	}
	var refresh []int64
	ask := func(id int64) {
		if !slices.Contains(refresh, id) {
			refresh = append(refresh, id)
		}
	}
	leaf, nodes, err := planChain(ctx, tx, section, chain, ask)
	if err != nil {
		return out, err
	}
	out.Item.Chain, out.Item.ID = nodes, max(leaf, 0)
	out.Item.State = PlanMatched
	if leaf < 0 {
		out.Item.State = PlanNew
	}
	if have && f.item != 0 && f.item != leaf {
		// The file's row leaves its item: the row is retired there, and the
		// item trashed if nothing else is on it.
		out.Item.State, out.Item.From = PlanMoved, f.item
		out.RetiresMedia = true
		out.TrashesItems, err = trashes(ctx, tx, f.item, f.media)
		if err != nil {
			return out, err
		}
		if n, err := supersededRows(ctx, tx, f.item, f.media); err != nil {
			return out, err
		} else {
			out.RemovesSuperseded += n
		}
		f, have = found{}, false
	}
	switch {
	case have && f.adopted:
		out.Media = MediaPlan{State: PlanAdopted, ID: f.media}
	case have:
		out.Media = MediaPlan{State: PlanSame, ID: f.media}
	default:
		out.Media = MediaPlan{State: PlanNew}
	}
	out.Media.PathChanges = have && f.file != c.PlexPath
	if leaf > 0 {
		n, err := supersededRows(ctx, tx, leaf, 0)
		if err != nil {
			return out, err
		}
		out.RemovesSuperseded += n
	}

	out.Streams = StreamsPlan{State: PlanKept}
	if seeded {
		switch {
		case !have:
			out.Streams = StreamsPlan{State: PlanReplaced, Why: "new media row"}
		case f.adopted:
			out.Streams = StreamsPlan{State: PlanReplaced, Why: "adopted row"}
		case f.probeHash != c.Input.ProbeHash:
			out.Streams = StreamsPlan{State: PlanReplaced, Why: "probe hash differs"}
		case f.seedVersion != SeedVersion:
			out.Streams = StreamsPlan{State: PlanReplaced, Why: "older row format"}
		}
	}
	out.Stamp.Changes = !have || f.adopted || f.seedKey != c.SeedKey || f.itemKey != c.Item.Key() ||
		(seeded && (f.probeHash != c.Input.ProbeHash || f.seedVersion != SeedVersion))
	if f.fileChanged(have, c, seeded) {
		target, err := refreshTarget(ctx, tx, leaf)
		if err != nil {
			return out, fmt.Errorf("plexproject: refresh target of item %d: %w", leaf, err)
		}
		ask(target)
	}
	out.Refresh, out.RefreshItems = len(refresh) > 0, len(refresh)
	return out, nil
}

// planChain is EnsureChain without its writes: each node's row as locate
// finds it, and the refreshes the walk would ask for, a new row standing
// as a negative id. It returns the leaf's id, negative when new.
func planChain(ctx context.Context, tx pgx.Tx, section int64, it Item, ask func(int64)) (int64, []NodePlan, error) {
	var parent *int64
	var asked int64
	var next int64 = -1
	nodes := make([]NodePlan, 0, len(it.Chain))
	for i, n := range it.Chain {
		row, err := locate(ctx, tx, section, parent, n)
		if i == len(it.Chain)-1 && it.hint != 0 && (errors.Is(err, pgx.ErrNoRows) || (err == nil && row.trashed && row.id != it.hint)) {
			h, ok, herr := hinted(ctx, tx, section, it, n.Type)
			if herr != nil {
				return 0, nil, herr
			}
			if ok {
				row, err = h, nil
			}
		}
		np := NodePlan{Type: typeNames[n.Type]}
		id := row.id
		var fill bool
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			id, np.State = next, PlanNew
			next--
			fill = true
		case err != nil:
			return 0, nil, fmt.Errorf("plexproject: %s %q: %w", typeNames[n.Type], n.GUID, err)
		default:
			np.ID, np.GUID, np.State = id, row.guid, PlanMatched
			guid := keyedGUID(row, n)
			switch {
			case guid != row.guid:
				np.State = PlanRekeyed
				// A row Plex filled takes the new guid's bundle hash and asks
				// for a refresh into that bundle.
				fill = row.hash != "" && BundleHash(guid) != row.hash
			case row.edition != n.Edition:
				np.State = PlanRekeyed
			case row.trashed:
				np.State = PlanRevived
			}
		}
		if fill {
			target := id
			if n.Type == TypeEpisode && parent != nil {
				target = *parent
			}
			if target != asked {
				ask(target)
				asked = target
			}
		}
		nodes = append(nodes, np)
		parent = &id
	}
	return *parent, nodes, nil
}

// trashes counts the items Apply trashes when media leaves item: the item
// if nothing else is live on it, and each parent left with nothing.
func trashes(ctx context.Context, tx pgx.Tx, item, media int64) (int, error) {
	n := 0
	gone := int64(0)
	for id := item; id != 0; {
		var parent *int64
		var live int
		if err := tx.QueryRow(ctx, `SELECT parent_id,
			(SELECT count(*) FROM media_items WHERE metadata_item_id = $1 AND deleted_at IS NULL AND id <> $2)
			+ (SELECT count(*) FROM metadata_items WHERE parent_id = $1 AND deleted_at IS NULL AND id <> $3)
			FROM metadata_items WHERE id = $1`, id, media, gone).Scan(&parent, &live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return n, nil
			}
			return n, err
		}
		if live > 0 {
			return n, nil
		}
		n++
		if parent == nil {
			return n, nil
		}
		gone, id = id, *parent
	}
	return n, nil
}

// supersededRows counts the deleted media rows clearSuperseded removes
// from item, given a live one beside them (leaving, the row about to be
// retired, counts as deleted and not live).
func supersededRows(ctx context.Context, tx pgx.Tx, item, leaving int64) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM media_items WHERE metadata_item_id = $1
		AND (deleted_at IS NOT NULL OR id = $2)
		AND coalesce(extra_data, '') NOT LIKE '%"`+MissingKey+`":%'
		AND EXISTS (SELECT 1 FROM media_items WHERE metadata_item_id = $1 AND deleted_at IS NULL AND id <> $2)`, item, leaving).Scan(&n)
	return n, err
}

// RatingChange is one row whose ratings would be written.
type RatingChange struct {
	Section  int64  `json:"section"`
	ID       int64  `json:"id"`
	GUID     string `json:"guid"`
	Title    string `json:"title"`
	Rating   Delta  `json:"rating"`
	Audience Delta  `json:"audienceRating"`
}

// Delta is a column before and after, points out of ten, null for none.
type Delta struct {
	From *float64 `json:"from"`
	To   *float64 `json:"to"`
}

// PlanRatings is ReconcileRatings without its write: the rows it would
// write, at most limit of them listed, and how many there are.
func (p *Projector) PlanRatings(ctx context.Context, section int64, want map[string]Rating, limit int) ([]RatingChange, int, error) {
	if len(want) == 0 {
		return nil, 0, nil
	}
	guids := make([]string, 0, len(want))
	for g := range want {
		guids = append(guids, g)
	}
	slices.Sort(guids)
	critic, audience := make([]*float64, len(guids)), make([]*float64, len(guids))
	for i, g := range guids {
		critic[i], audience[i] = points(want[g].Critic), points(want[g].Audience)
	}
	rows, err := p.DB.Query(ctx, `SELECT m.id, m.guid::text, coalesce(m.title, ''), m.rating::float8, m.audience_rating::float8, w.critic, w.audience
		FROM metadata_items m
		JOIN unnest($2::text[], $3::float8[], $4::float8[]) AS w(guid, critic, audience) ON split_part(m.guid, $7, 1) = w.guid
		WHERE m.library_section_id = $1 AND m.metadata_type IN ($5, $6) AND m.deleted_at IS NULL
		AND (m.rating IS DISTINCT FROM w.critic OR m.audience_rating IS DISTINCT FROM w.audience)
		ORDER BY m.id`,
		section, guids, critic, audience, int(TypeMovie), int(TypeShow), editionMarker)
	if err != nil {
		return nil, 0, fmt.Errorf("plexproject: ratings of section %d: %w", section, err)
	}
	defer rows.Close()
	var out []RatingChange
	total := 0
	for rows.Next() {
		c := RatingChange{Section: section}
		if err := rows.Scan(&c.ID, &c.GUID, &c.Title, &c.Rating.From, &c.Audience.From, &c.Rating.To, &c.Audience.To); err != nil {
			return nil, 0, err
		}
		total++
		if len(out) < limit {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, total, rows.Err()
}
