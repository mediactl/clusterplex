package plexproject

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// badge gives an item one Rating as PMS stores a provider's: a tagging on
// the item, in the provider's order, whose tag says whose rating it is.
func badge(t *testing.T, conn *pgx.Conn, item int64, index int, image, kind, value string) {
	t.Helper()
	ctx := context.Background()
	// Ids are given: other tests of the package insert tags with ids of
	// their own, which the table's sequence knows nothing of.
	var tag int64
	require.NoError(t, conn.QueryRow(ctx, `INSERT INTO tags (id, tag, tag_type, extra_data, created_at, updated_at)
		SELECT coalesce(max(id), 0) + 1, $1, 316, $2, 1790800000, 1790800000 FROM tags RETURNING id`,
		image, `{"at:type":"`+kind+`","url":"at%3Atype=`+kind+`"}`).Scan(&tag))
	_, err := conn.Exec(ctx, `INSERT INTO taggings (id, metadata_item_id, tag_id, "index", text, created_at)
		SELECT coalesce(max(id), 0) + 1, $1, $2, $3, $4, 1790800000 FROM taggings`,
		item, tag, index, value)
	require.NoError(t, err)
}

func rowByGUID(t *testing.T, conn *pgx.Conn, section int64, guid string) int64 {
	t.Helper()
	var id int64
	require.NoError(t, conn.QueryRow(context.Background(),
		"SELECT id FROM metadata_items WHERE library_section_id = $1 AND guid = $2 AND deleted_at IS NULL", section, guid).Scan(&id))
	return id
}

// The ratings a refresh erased are put back from the badges Plex itself
// stored at that refresh: the first critic's and the first audience's, in
// the provider's order. Only a row with both columns empty is written, so
// a rating told since is never replaced by an older badge, and an item
// with no badge, or another section's, is left alone.
func TestErasedRatingsAreFilledFromTheBadgesPlexKeeps(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	section, loc := newSection(t, conn, "Movies "+t.Name(), 1, "/media/movies")
	other, otherLoc := newSection(t, conn, "Other "+t.Name(), 1, "/media/other")
	p := projector(conn, &refreshes{})

	heat, ronin, bare, told := movieItem("b-heat", "", "Heat"), movieItem("b-ronin", "", "Ronin"), movieItem("b-bare", "", "Unrated"), movieItem("b-told", "", "Told since")
	require.NoError(t, p.Apply(ctx, section, loc, change("bf1", "/media/movies/Heat (1995)/Heat.mkv", "k1", heat)))
	require.NoError(t, p.Apply(ctx, section, loc, change("bf2", "/media/movies/Ronin (1998)/Ronin.mkv", "k2", ronin)))
	require.NoError(t, p.Apply(ctx, section, loc, change("bf3", "/media/movies/Unrated (2000)/Unrated.mkv", "k3", bare)))
	require.NoError(t, p.Apply(ctx, section, loc, change("bf4", "/media/movies/Told (2001)/Told.mkv", "k4", told)))
	require.NoError(t, p.Apply(ctx, other, otherLoc, change("bf5", "/media/other/Heat (1995)/Heat.mkv", "k5", heat)))

	heatRow := rowByGUID(t, conn, section, heat.Chain[0].GUID)
	// As talos holds Heat's: IMDb, TMDB, the Tomatometer, the audience score.
	badge(t, conn, heatRow, 0, "imdb://image.rating", "audience", "8.3")
	badge(t, conn, heatRow, 1, "themoviedb://image.rating", "audience", "8.0")
	badge(t, conn, heatRow, 2, "rottentomatoes://image.rating.ripe", "critic", "8.4")
	badge(t, conn, heatRow, 3, "rottentomatoes://image.rating.upright", "audience", "9.4")
	// No critic, and a badge that is no number.
	roninRow := rowByGUID(t, conn, section, ronin.Chain[0].GUID)
	badge(t, conn, roninRow, 0, "metacritic://image.rating", "critic", "n/a")
	badge(t, conn, roninRow, 1, "themoviedb://image.rating", "audience", "7.3")
	toldRow := rowByGUID(t, conn, section, told.Chain[0].GUID)
	badge(t, conn, toldRow, 0, "imdb://image.rating", "audience", "6.0")
	_, err := conn.Exec(ctx, "UPDATE metadata_items SET audience_rating = 6.4 WHERE id = $1", toldRow)
	require.NoError(t, err)
	badge(t, conn, rowByGUID(t, conn, other, heat.Chain[0].GUID), 0, "imdb://image.rating", "audience", "8.3")

	n, err := p.FillRatingsFromBadges(ctx, section)
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	c, a := ratingsOfRow(t, conn, section, heat.Chain[0].GUID)
	require.Equal(t, []*float64{f(8.4), f(8.3)}, []*float64{c, a}, "the first critic's and the first audience's")
	c, a = ratingsOfRow(t, conn, section, ronin.Chain[0].GUID)
	require.Nil(t, c, "a badge that is no number is no rating")
	require.Equal(t, f(7.3), a)
	c, a = ratingsOfRow(t, conn, section, bare.Chain[0].GUID)
	require.Nil(t, c)
	require.Nil(t, a, "no badge, no rating")
	_, a = ratingsOfRow(t, conn, section, told.Chain[0].GUID)
	require.Equal(t, f(6.4), a, "a rating told since the refresh is not replaced by the badge")
	_, a = ratingsOfRow(t, conn, other, heat.Chain[0].GUID)
	require.Nil(t, a, "another section waits for its own pass")

	n, err = p.FillRatingsFromBadges(ctx, section)
	require.NoError(t, err)
	require.Zero(t, n, "nothing is empty that has a badge")

	// Plex refreshes Heat: both columns go, the badges stay, and it is put back.
	_, err = conn.Exec(ctx, "UPDATE metadata_items SET rating = NULL, audience_rating = NULL WHERE id = $1", heatRow)
	require.NoError(t, err)
	n, err = p.FillRatingsFromBadges(ctx, section)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	c, a = ratingsOfRow(t, conn, section, heat.Chain[0].GUID)
	require.Equal(t, []*float64{f(8.4), f(8.3)}, []*float64{c, a})
}

// A file's rows are found by the file: the row its document's first item
// carries and the row on each other episode it holds. DeleteFile removes
// those it is not told to keep, and Stamps reads what a sync compares.
func TestAFilesRowsAreFoundByTheFile(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	section, loc := newSection(t, conn, "Movies "+t.Name(), 1, "/media/movies")
	p := projector(conn, &refreshes{})
	a, b, c, other := movieItem("p-a", "", "A"), movieItem("p-b", "", "B"), movieItem("p-c", "", "C"), movieItem("p-o", "", "Other")
	// One file on three items, as a file holding three episodes is, and a
	// file whose id begins the same.
	require.NoError(t, p.Apply(ctx, section, loc, change("pf1", "/media/movies/A/A.mkv", "v1", a)))
	require.NoError(t, p.Apply(ctx, section, loc, change(CoveredUID("pf1", "b"), "/media/movies/A/A.mkv", "v1", b)))
	require.NoError(t, p.Apply(ctx, section, loc, change(CoveredUID("pf1", "c"), "/media/movies/A/A.mkv", "v1", c)))
	require.NoError(t, p.Apply(ctx, section, loc, change("pf10", "/media/movies/O/O.mkv", "v9", other)))

	stamps, err := p.Stamps(ctx, section)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"pf1": "v1", "pf1#b": "v1", "pf1#c": "v1", "pf10": "v9"}, stamps)

	// It holds one episode fewer now.
	n, err := p.DeleteFile(ctx, section, "pf1", []string{"pf1", "pf1#b"})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	stamps, err = p.Stamps(ctx, section)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"pf1": "v1", "pf1#b": "v1", "pf10": "v9"}, stamps)

	// And is gone: every row of it, and no row of the file named like it.
	n, err = p.DeleteFile(ctx, section, "pf1", nil)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	stamps, err = p.Stamps(ctx, section)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"pf10": "v9"}, stamps)
	n, err = p.DeleteFile(ctx, section, "pf1", nil)
	require.NoError(t, err)
	require.Zero(t, n)
}
