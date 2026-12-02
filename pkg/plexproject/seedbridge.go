package plexproject

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mediactl/clusterplex/pkg/plexseed"
)

// SeedKeys are one MediaFile's seed keys at the cutover to clustarr's
// library_v1: Old as today's reader computes it from the JSON tables, New
// the v2 form a library_v1 read gives (clustarrobj.SeedKeyV2).
type SeedKeys struct{ Old, New string }

// BridgeReport is what BridgeSeedKeys found and did.
type BridgeReport struct {
	// Rows are the live media rows that carry a file's stamp.
	Rows int
	// Stamped rows held their file's current old key and now hold its v2
	// key; Stale rows held another key, and are left for the reconcile to
	// seed; Unknown rows name a file the library does not hold.
	Stamped, Stale, Unknown int
	// Keys are each stamped row's keys, by media item id: the old key it
	// held and the v2 key it was given. RestoreSeedKeys puts the old ones
	// back for a rollback of cluster-plex to the old reader.
	Keys map[int64]SeedKeys
}

// BridgeSeedKeys carries Plex's media rows across the cutover without a
// re-seed: a row whose stored key (cp:seedKey) is its file's current
// old-form key was seeded from exactly that file, so it takes the file's
// v2 key and is current to the new reader; any other row is left as it is
// -- the new reader sees a key that differs and seeds it, as it would
// have. With write false it only counts. Every other key of extra_data is
// kept.
func BridgeSeedKeys(ctx context.Context, tx pgx.Tx, keys map[string]SeedKeys, write bool) (BridgeReport, error) {
	r := BridgeReport{Keys: map[int64]SeedKeys{}}
	rows, err := tx.Query(ctx, `SELECT id, coalesce(extra_data, '') FROM media_items
		WHERE deleted_at IS NULL AND extra_data LIKE '%"`+FileUIDKey+`"%'`)
	if err != nil {
		return r, fmt.Errorf("plexproject: read the media rows: %w", err)
	}
	type stamp struct {
		id    int64
		extra map[string]string
		new   string
	}
	var stamps []stamp
	for rows.Next() {
		var id int64
		var extra string
		if err := rows.Scan(&id, &extra); err != nil {
			rows.Close()
			return r, fmt.Errorf("plexproject: read the media rows: %w", err)
		}
		m := extraMap(extra)
		uid, stored := m[FileUIDKey], m[SeedKeyKey]
		if uid == "" || stored == "" {
			continue
		}
		r.Rows++
		k, ok := keys[uid]
		switch {
		case !ok:
			r.Unknown++
		case stored == k.Old && k.New != "":
			r.Stamped++
			r.Keys[id] = k
			stamps = append(stamps, stamp{id: id, extra: m, new: k.New})
		default:
			r.Stale++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, fmt.Errorf("plexproject: read the media rows: %w", err)
	}
	if !write {
		return r, nil
	}
	for _, s := range stamps {
		s.extra[SeedKeyKey] = s.new
		if _, err := tx.Exec(ctx, `UPDATE media_items SET extra_data = $2 WHERE id = $1`, s.id, plexseed.ExtraData(s.extra)); err != nil {
			return r, fmt.Errorf("plexproject: stamp media row %d: %w", s.id, err)
		}
	}
	return r, nil
}

// RestoreReport is what RestoreSeedKeys found and did.
type RestoreReport struct {
	// Restored rows held the v2 key the bridge wrote and hold their old
	// key again; Moved rows were seeded since (another key), and are left.
	Restored, Moved int
}

// RestoreSeedKeys undoes BridgeSeedKeys for a rollback of cluster-plex to
// the old reader: a row that still holds the v2 key the bridge gave it
// takes its old key back; a row seeded since is left, as the reader will
// seed it again either way. With write false it only counts.
func RestoreSeedKeys(ctx context.Context, tx pgx.Tx, keys map[int64]SeedKeys, write bool) (RestoreReport, error) {
	var r RestoreReport
	for id, k := range keys {
		var extra string
		err := tx.QueryRow(ctx, `SELECT coalesce(extra_data, '') FROM media_items WHERE id = $1 AND deleted_at IS NULL`, id).Scan(&extra)
		if errors.Is(err, pgx.ErrNoRows) {
			r.Moved++
			continue
		}
		if err != nil {
			return r, fmt.Errorf("plexproject: read media row %d: %w", id, err)
		}
		m := extraMap(extra)
		if m[SeedKeyKey] != k.New {
			r.Moved++
			continue
		}
		r.Restored++
		if !write {
			continue
		}
		m[SeedKeyKey] = k.Old
		if _, err := tx.Exec(ctx, `UPDATE media_items SET extra_data = $2 WHERE id = $1`, id, plexseed.ExtraData(m)); err != nil {
			return r, fmt.Errorf("plexproject: restore media row %d: %w", id, err)
		}
	}
	return r, nil
}
