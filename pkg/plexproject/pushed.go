package plexproject

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// What a pushed library needs of the projector beside Apply and Delete
// (the 2026-12-02 pushed-library design): a file's rows found by the file,
// the stamps a sync compares, and the ratings a refresh erased put back
// from what Plex itself keeps.

// DeleteFile removes the live media rows of the file fileUID from the
// section, except those stamped with a uid in keep: the row on the item
// the file's document names (stamped fileUID) and the row on each other
// episode it holds ([CoveredUID]). With keep nil every row of the file
// goes: the file was deleted, or is in another section now. It reports
// how many rows it removed.
func (p *Projector) DeleteFile(ctx context.Context, section int64, fileUID string, keep []string) (int, error) {
	uids, err := p.fileRows(ctx, section, fileUID, keep)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, uid := range uids {
		if err := p.Delete(ctx, section, uid); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// CountFile is how many rows DeleteFile would remove, and removes none.
func (p *Projector) CountFile(ctx context.Context, section int64, fileUID string, keep []string) (int, error) {
	uids, err := p.fileRows(ctx, section, fileUID, keep)
	return len(uids), err
}

// fileRows are the stamps of the file's live media rows in the section but
// those in keep, each once.
func (p *Projector) fileRows(ctx context.Context, section int64, fileUID string, keep []string) ([]string, error) {
	// A uid holds none of LIKE's wildcards: the pushed routes refuse an id
	// that could (plexpush), and clustarr's is a UUID.
	rows, err := p.DB.Query(ctx, `SELECT DISTINCT coalesce(extra_data, '') FROM media_items
		WHERE library_section_id = $1 AND deleted_at IS NULL AND (extra_data LIKE $2 OR extra_data LIKE $3)`,
		section, `%"`+FileUIDKey+`":"`+fileUID+`"%`, `%"`+FileUIDKey+`":"`+fileUID+`#%`)
	if err != nil {
		return nil, fmt.Errorf("plexproject: rows of file %s: %w", fileUID, err)
	}
	extras, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("plexproject: rows of file %s: %w", fileUID, err)
	}
	var out []string
	seen := map[string]bool{}
	for _, extra := range extras {
		uid := extraMap(extra)[FileUIDKey]
		if uid == "" || seen[uid] || slices.Contains(keep, uid) {
			continue
		}
		seen[uid] = true
		out = append(out, uid)
	}
	return out, nil
}

// Stamps reads the section's live stamped media rows: each row's
// cp:mediaFile stamp and the version it was last applied at (cp:seedKey).
// A sync compares them with what the pusher holds.
func (p *Projector) Stamps(ctx context.Context, section int64) (map[string]string, error) {
	have, _, err := p.liveRows(ctx, section, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(have))
	for uid, st := range have {
		out[uid] = st.seedKey
	}
	return out, nil
}

// ratingTagType is the tag_type of the Rating a metadata provider answers
// for an item: PMS keeps each as a tagging on the item, in the provider's
// order, the value in the tagging's text and the tag's extra_data saying
// whose it is (at:type critic or audience; talos, 2026-12-02).
const ratingTagType = 316

// FillRatingsFromBadges gives each of the section's movies and shows whose
// two sortable ratings are both empty the ratings Plex itself holds for it
// as badges: the first critic's and the first audience's, in the order the
// provider answered them. It reports how many rows it wrote.
//
// PMS fills neither column from a custom provider and sets both to NULL at
// every metadata refresh of the item ([Rating]), but the refresh stores the
// provider's Rating list on the item. So what a refresh erased is put back
// from Plex's own rows, with no pusher and no cache; on talos the rule
// equalled the columns on 1,280 of 1,284 movies and 553 of 556 shows
// (2026-12-02). Only a row with both columns empty is written, so a rating
// a pusher told since the refresh is never replaced by an older badge, and
// an item with no badge keeps none.
func (p *Projector) FillRatingsFromBadges(ctx context.Context, section int64) (int64, error) {
	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE metadata_items m SET rating = b.critic, audience_rating = b.audience
		FROM (
			SELECT g.metadata_item_id AS id,
			       (array_agg(g.text::float8 ORDER BY g."index", g.id) FILTER (WHERE t.extra_data LIKE '%"at:type":"critic"%'))[1] AS critic,
			       (array_agg(g.text::float8 ORDER BY g."index", g.id) FILTER (WHERE t.extra_data LIKE '%"at:type":"audience"%'))[1] AS audience
			FROM taggings g
			JOIN tags t ON t.id = g.tag_id AND t.tag_type = $4
			JOIN metadata_items s ON s.id = g.metadata_item_id
			WHERE s.library_section_id = $1 AND s.metadata_type IN ($2, $3) AND s.deleted_at IS NULL
			AND s.rating IS NULL AND s.audience_rating IS NULL
			AND g.text ~ '^[0-9]+(\.[0-9]+)?$' AND g.text::float8 > 0
			GROUP BY g.metadata_item_id
		) b
		WHERE m.id = b.id AND m.rating IS NULL AND m.audience_rating IS NULL
		AND (b.critic IS NOT NULL OR b.audience IS NOT NULL)`,
		section, int(TypeMovie), int(TypeShow), ratingTagType)
	if err != nil {
		return 0, fmt.Errorf("plexproject: ratings of section %d from its badges: %w", section, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("plexproject: ratings of section %d from its badges: %w", section, err)
	}
	return tag.RowsAffected(), nil
}
