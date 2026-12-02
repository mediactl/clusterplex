package plexproject

import (
	"context"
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
	// Old is each stamped row's key before, by media item id: a rollback
	// of cluster-plex to the old reader puts them back, or seeds again.
	Old map[int64]string
}

// BridgeSeedKeys carries Plex's media rows across the cutover without a
// re-seed: a row whose stored key (cp:seedKey) is its file's current
// old-form key was seeded from exactly that file, so it takes the file's
// v2 key and is current to the new reader; any other row is left as it is
// -- the new reader sees a key that differs and seeds it, as it would
// have. With write false it only counts. Every other key of extra_data is
// kept.
func BridgeSeedKeys(ctx context.Context, tx pgx.Tx, keys map[string]SeedKeys, write bool) (BridgeReport, error) {
	r := BridgeReport{Old: map[int64]string{}}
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
			r.Old[id] = stored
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
