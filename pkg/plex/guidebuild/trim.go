package guidebuild

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Trimmed is what a Trim took out of a guide.
type Trimmed struct {
	// Airings is the airings that had ended, Items the episodes, movies,
	// seasons and shows left with nothing to air.
	Airings, Items int64
}

// Trim takes out of the built guide in schema, in tx, every airing that
// ended at or before before, and what that leaves with nothing to air: the
// airing's part, an episode or a movie with no airing left, a season with
// no episode, a show with no season, and their taggings. An item that
// keeps an airing has its media_item_count lowered by the airings it lost.
// The guide is then what Build writes at before from the same listings,
// which leaves out an airing over by then and plans no item for one
// (TestATrimmedGuideIsTheGuideBuiltThen).
//
// PMS does this to a guide it writes itself, every five minutes, for
// airings over more than three hours. On a guide the managers build its
// writes are held (the guide has one writer), so it was told each purge
// had run and found every one of those airings again at the next: on
// talos, 2026-12-02, 28 CPU-seconds of PMS and 7 of PostgreSQL every five
// minutes for 2,530 airings, climbing by 500 airings an hour from three
// hours after a build to the next build (CLAUDE.md, "Where the Plex pod's
// CPU and memory go"). The guide's writer trims it instead, ahead of PMS's
// three hours, so PMS's purge finds nothing to do.
//
// An item is tagged with each channel it airs on, and a show with each its
// episodes air on (Plan's link): a channel's tagging goes with the item's,
// or the show's episodes', last airing there. The tags themselves stay,
// the channels' as a build leaves a lineup's channels with nothing listed,
// the rest unused until the next build; so do the sections.
func Trim(ctx context.Context, tx pgx.Tx, schema string, before time.Time) (Trimmed, error) {
	q := func(table string) string { return pgx.Identifier{schema, table}.Sanitize() }
	var out Trimmed

	rows, err := tx.Query(ctx, "DELETE FROM "+q("media_items")+" WHERE ends_at <= $1 RETURNING id, metadata_item_id", before.Unix())
	if err != nil {
		return out, fmt.Errorf("guidebuild: trim the airings: %w", err)
	}
	var media []int64
	lost := map[int64]int64{}
	for rows.Next() {
		var id int64
		var item *int64
		if err := rows.Scan(&id, &item); err != nil {
			rows.Close()
			return out, fmt.Errorf("guidebuild: trim the airings: %w", err)
		}
		media = append(media, id)
		if item != nil {
			lost[*item]++
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("guidebuild: trim the airings: %w", err)
	}
	if len(media) == 0 {
		return out, nil
	}
	out.Airings = int64(len(media))
	for _, table := range []string{"media_parts", "media_streams"} {
		if _, err := tx.Exec(ctx, "DELETE FROM "+q(table)+" WHERE media_item_id = ANY($1)", media); err != nil {
			return out, fmt.Errorf("guidebuild: trim %s: %w", table, err)
		}
	}

	items := make([]int64, 0, len(lost))
	counts := make([]int64, 0, len(lost))
	for id, n := range lost {
		items = append(items, id)
		counts = append(counts, n)
	}
	// The shows whose episodes lost an airing, read while the episodes are
	// still there.
	rows, err = tx.Query(ctx, "SELECT DISTINCT season.parent_id FROM "+q("metadata_items")+" e JOIN "+q("metadata_items")+
		" season ON season.id = e.parent_id WHERE e.id = ANY($1) AND season.parent_id IS NOT NULL", items)
	if err != nil {
		return out, fmt.Errorf("guidebuild: trim: the shows: %w", err)
	}
	shows, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return out, fmt.Errorf("guidebuild: trim: the shows: %w", err)
	}
	// What lost every airing goes, and then, level by level, what that
	// leaves with no child: an episode's season, a season's show.
	gone, parents, err := deleteItems(ctx, tx, "DELETE FROM "+q("metadata_items")+" m WHERE m.id = ANY($1) AND NOT EXISTS (SELECT 1 FROM "+
		q("media_items")+" a WHERE a.metadata_item_id = m.id) RETURNING m.id, m.parent_id", items)
	if err != nil {
		return out, err
	}
	for len(parents) > 0 {
		var more []int64
		more, parents, err = deleteItems(ctx, tx, "DELETE FROM "+q("metadata_items")+" m WHERE m.id = ANY($1) AND m.metadata_type IN ($2, $3)"+
			" AND NOT EXISTS (SELECT 1 FROM "+q("metadata_items")+" c WHERE c.parent_id = m.id) RETURNING m.id, m.parent_id",
			parents, TypeShow, TypeSeason)
		if err != nil {
			return out, err
		}
		gone = append(gone, more...)
	}
	out.Items = int64(len(gone))
	if len(gone) > 0 {
		if _, err := tx.Exec(ctx, "DELETE FROM "+q("taggings")+" WHERE metadata_item_id = ANY($1)", gone); err != nil {
			return out, fmt.Errorf("guidebuild: trim the taggings: %w", err)
		}
	}
	// A channel's tagging on an item that no longer airs there, and on a
	// show none of whose episodes does.
	if _, err := tx.Exec(ctx, "DELETE FROM "+q("taggings")+" g USING "+q("tags")+" t WHERE t.id = g.tag_id AND t.tag_type = $2"+
		" AND g.metadata_item_id = ANY($1) AND NOT EXISTS (SELECT 1 FROM "+q("media_items")+
		" a WHERE a.metadata_item_id = g.metadata_item_id AND a.channel_id = g.tag_id)", items, TagChannel); err != nil {
		return out, fmt.Errorf("guidebuild: trim the items' channels: %w", err)
	}
	if len(shows) > 0 {
		if _, err := tx.Exec(ctx, "DELETE FROM "+q("taggings")+" g USING "+q("tags")+" t WHERE t.id = g.tag_id AND t.tag_type = $2"+
			" AND g.metadata_item_id = ANY($1) AND NOT EXISTS (SELECT 1 FROM "+q("metadata_items")+" season JOIN "+q("metadata_items")+
			" e ON e.parent_id = season.id JOIN "+q("media_items")+" a ON a.metadata_item_id = e.id"+
			" WHERE season.parent_id = g.metadata_item_id AND a.channel_id = g.tag_id)", shows, TagChannel); err != nil {
			return out, fmt.Errorf("guidebuild: trim the shows' channels: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, "UPDATE "+q("metadata_items")+" m SET media_item_count = GREATEST(COALESCE(m.media_item_count, 0) - w.n, 0)"+
		" FROM unnest($1::bigint[], $2::bigint[]) AS w(id, n) WHERE m.id = w.id", items, counts); err != nil {
		return out, fmt.Errorf("guidebuild: lower the counts of what still airs: %w", err)
	}
	return out, nil
}

// deleteItems runs a DELETE ... RETURNING id, parent_id over ids and
// answers the rows it deleted and their parents, each once.
func deleteItems(ctx context.Context, tx pgx.Tx, sql string, args ...any) (gone, parents []int64, err error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("guidebuild: trim the items: %w", err)
	}
	defer rows.Close()
	seen := map[int64]bool{}
	for rows.Next() {
		var id int64
		var parent *int64
		if err := rows.Scan(&id, &parent); err != nil {
			return nil, nil, fmt.Errorf("guidebuild: trim the items: %w", err)
		}
		gone = append(gone, id)
		if parent != nil && !seen[*parent] {
			seen[*parent] = true
			parents = append(parents, *parent)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("guidebuild: trim the items: %w", err)
	}
	return gone, parents, nil
}
