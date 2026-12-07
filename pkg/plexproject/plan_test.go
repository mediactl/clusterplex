package plexproject

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// snapshot is every row of the tables a projection writes, hashed, with
// their counts and the position of every sequence: two equal snapshots are
// a database nothing touched, not even to take an id.
func snapshot(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	ctx := context.Background()
	out := ""
	for _, tbl := range []string{
		"metadata_items", "media_items", "media_parts", "media_streams", "directories",
		"taggings", "tags", "metadata_item_settings", "section_locations", "library_sections",
	} {
		var n int
		var h string
		require.NoError(t, conn.QueryRow(ctx, `SELECT count(*), coalesce(md5(string_agg(x::text, '|' ORDER BY x::text)), '') FROM `+tbl+` x`).Scan(&n, &h))
		out += tbl + "=" + h + "\n"
	}
	var seqs string
	require.NoError(t, conn.QueryRow(ctx, `SELECT coalesce(string_agg(sequencename || '=' || coalesce(last_value::text, '-'), ',' ORDER BY sequencename), '')
		FROM pg_sequences WHERE schemaname = current_schema()`).Scan(&seqs))
	return out + seqs
}

func streamIDs(t *testing.T, conn *pgx.Conn, media int64) []int64 {
	t.Helper()
	rows, err := conn.Query(context.Background(), `SELECT id FROM media_streams WHERE media_item_id = $1 ORDER BY id`, media)
	require.NoError(t, err)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	require.NoError(t, err)
	return ids
}

// A file watch mode projected, posted as the pusher would post it (the
// same item, the same probe, its own version): the plan says it is
// matched, its media row the same, its streams kept, no refresh, and the
// stamp the one thing that changes -- and the database is as it was,
// sequences and all. The Apply that follows does what the plan said.
func TestAPlanOfAFileWatchProjectedSaysNothingOfPlexMoves(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	section, loc := newSection(t, conn, "Movies "+t.Name(), 1, "/media/movies")
	refreshed := &refreshes{}
	p := projector(conn, refreshed)
	heat := movieItem("pl-heat", "", "Heat")
	require.NoError(t, p.Apply(ctx, section, loc, change("plf1", "/media/movies/Heat (1995)/Heat.mkv", "watch-key", heat)))
	media := mediaID(t, conn, section, "plf1")
	streams := streamIDs(t, conn, media)
	require.NotEmpty(t, streams)
	refreshed.ids = nil

	posted := change("plf1", "/media/movies/Heat (1995)/Heat.mkv", "push-v1", heat)
	posted.Input.ProbeHash = "p-watch-key" // the probe is the same; only the version is the pusher's
	before := snapshot(t, conn)
	plan, err := p.Plan(ctx, section, loc, posted)
	require.NoError(t, err)
	require.Equal(t, before, snapshot(t, conn), "a plan writes nothing")

	require.False(t, plan.Current, "the stamp is the watch's, so Apply runs")
	require.Equal(t, PlanMatched, plan.Item.State)
	require.Equal(t, []string{"movie"}, []string{plan.Item.Chain[0].Type})
	require.Equal(t, PlanMatched, plan.Item.Chain[0].State)
	require.Equal(t, PlanSame, plan.Media.State)
	require.Equal(t, media, plan.Media.ID)
	require.False(t, plan.Media.PathChanges)
	require.Equal(t, PlanKept, plan.Streams.State)
	require.False(t, plan.Refresh)
	require.True(t, plan.Stamp.Changes)
	require.Equal(t, "watch-key", plan.Stamp.SeedKeyFrom)
	require.Equal(t, "push-v1", plan.Stamp.SeedKeyTo)
	require.False(t, plan.RetiresMedia)
	require.Zero(t, plan.TrashesItems)
	require.Zero(t, plan.RemovesSuperseded)
	require.Empty(t, refreshed.ids)

	// The real Apply does what it said.
	require.NoError(t, p.Apply(ctx, section, loc, posted))
	require.Equal(t, media, mediaID(t, conn, section, "plf1"))
	require.Equal(t, streams, streamIDs(t, conn, media), "the streams are the ones there were")
	require.Empty(t, refreshed.ids, "no refresh asked")
	stamps, err := p.Stamps(ctx, section)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"plf1": "push-v1"}, stamps)

	// And now the row is current: a second plan says Apply writes nothing.
	plan, err = p.Plan(ctx, section, loc, posted)
	require.NoError(t, err)
	require.True(t, plan.Current)
	require.False(t, plan.Stamp.Changes || plan.Refresh)
}

// A probe that moved replaces the streams and, as Apply does, asks Plex to
// refresh the item; a path that moved says so.
func TestAPlanOfAChangedProbeReplacesTheStreams(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	section, loc := newSection(t, conn, "Movies "+t.Name(), 1, "/media/movies")
	refreshed := &refreshes{}
	p := projector(conn, refreshed)
	heat := movieItem("pr-heat", "", "Heat")
	require.NoError(t, p.Apply(ctx, section, loc, change("prf1", "/media/movies/Heat/Heat.mkv", "k1", heat)))
	media := mediaID(t, conn, section, "prf1")
	streams := streamIDs(t, conn, media)
	refreshed.ids = nil

	posted := change("prf1", "/media/movies/Heat/Heat.mp4", "k2", heat) // a transcode: another probe, another file
	before := snapshot(t, conn)
	plan, err := p.Plan(ctx, section, loc, posted)
	require.NoError(t, err)
	require.Equal(t, before, snapshot(t, conn))
	require.Equal(t, PlanMatched, plan.Item.State)
	require.Equal(t, PlanSame, plan.Media.State)
	require.True(t, plan.Media.PathChanges)
	require.Equal(t, StreamsPlan{State: PlanReplaced, Why: "probe hash differs"}, plan.Streams)
	require.True(t, plan.Refresh)
	require.Equal(t, 1, plan.RefreshItems)
	require.Equal(t, "p-k1", plan.Stamp.ProbeHashFrom)
	require.Equal(t, "p-k2", plan.Stamp.ProbeHashTo)

	require.NoError(t, p.Apply(ctx, section, loc, posted))
	require.Len(t, refreshed.ids, plan.RefreshItems, "the refreshes asked are the ones planned")
	require.NotEqual(t, streams, streamIDs(t, conn, media), "the streams are replaced")
}

// A file Plex has no row for is new on every count, and one posted under
// another item than its row is on has moved: the old row retired there, its
// item trashed, a media row of its own on the new.
func TestAPlanOfANewFileAndOfAFileThatMoved(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	section, loc := newSection(t, conn, "Movies "+t.Name(), 1, "/media/movies")
	refreshed := &refreshes{}
	p := projector(conn, refreshed)

	heat := movieItem("pn-heat", "", "Heat")
	fresh := change("pnf1", "/media/movies/Heat/Heat.mkv", "k1", heat)
	before := snapshot(t, conn)
	plan, err := p.Plan(ctx, section, loc, fresh)
	require.NoError(t, err)
	require.Equal(t, before, snapshot(t, conn))
	require.Equal(t, PlanNew, plan.Item.State)
	require.Equal(t, PlanNew, plan.Item.Chain[0].State)
	require.Equal(t, PlanNew, plan.Media.State)
	require.Equal(t, PlanReplaced, plan.Streams.State)
	require.True(t, plan.Refresh)
	require.True(t, plan.Stamp.Changes)
	require.NoError(t, p.Apply(ctx, section, loc, fresh))
	require.Len(t, refreshed.ids, plan.RefreshItems)

	ronin := movieItem("pn-ronin", "", "Ronin")
	moved := change("pnf1", "/media/movies/Heat/Heat.mkv", "k2", ronin)
	before = snapshot(t, conn)
	plan, err = p.Plan(ctx, section, loc, moved)
	require.NoError(t, err)
	require.Equal(t, before, snapshot(t, conn))
	require.Equal(t, PlanMoved, plan.Item.State)
	require.NotZero(t, plan.Item.From)
	require.Equal(t, PlanNew, plan.Media.State, "a media row of its own on the item it moved to")
	require.True(t, plan.RetiresMedia)
	require.Equal(t, 1, plan.TrashesItems)
	require.Equal(t, PlanReplaced, plan.Streams.State)

	oldItem := rowByGUID(t, conn, section, heat.Chain[0].GUID)
	require.Equal(t, oldItem, plan.Item.From)
	require.NoError(t, p.Apply(ctx, section, loc, moved))
	require.Equal(t, 1, count(t, conn, `SELECT count(*) FROM metadata_items WHERE id = $1 AND deleted_at IS NOT NULL`, oldItem), "the item it left is trashed")
}

// What a sync's deletions would be is what DeleteFile does, counted; and
// the ratings a dry run lists are the rows the real pass then writes.
func TestACountOfAFilesRowsAndAPlanOfRatingsMatchTheRealCalls(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	section, loc := newSection(t, conn, "Movies "+t.Name(), 1, "/media/movies")
	p := projector(conn, &refreshes{})
	a, b := movieItem("pc-a", "", "A"), movieItem("pc-b", "", "B")
	require.NoError(t, p.Apply(ctx, section, loc, change("pcf1", "/media/movies/A/A.mkv", "v1", a)))
	require.NoError(t, p.Apply(ctx, section, loc, change(CoveredUID("pcf1", "b"), "/media/movies/A/A.mkv", "v1", b)))

	before := snapshot(t, conn)
	n, err := p.CountFile(ctx, section, "pcf1", []string{"pcf1"})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, before, snapshot(t, conn))
	removed, err := p.DeleteFile(ctx, section, "pcf1", []string{"pcf1"})
	require.NoError(t, err)
	require.Equal(t, n, removed)

	want := map[string]Rating{a.Chain[0].GUID: {Critic: 87, Audience: 83}, "plex://movie/none": {Critic: 50}}
	before = snapshot(t, conn)
	rows, total, err := p.PlanRatings(ctx, section, want, 50)
	require.NoError(t, err)
	require.Equal(t, before, snapshot(t, conn))
	require.Equal(t, 1, total)
	require.Len(t, rows, 1)
	require.Nil(t, rows[0].Rating.From)
	require.Equal(t, f(8.7), rows[0].Rating.To)
	require.Equal(t, f(8.3), rows[0].Audience.To)
	require.Equal(t, "A", rows[0].Title)
	wrote, err := p.ReconcileRatings(ctx, section, want)
	require.NoError(t, err)
	require.EqualValues(t, total, wrote)
	_, total, err = p.PlanRatings(ctx, section, want, 50)
	require.NoError(t, err)
	require.Zero(t, total, "nothing left to write")
	rows, total, err = p.PlanRatings(ctx, section, map[string]Rating{a.Chain[0].GUID: {}}, 0)
	require.NoError(t, err)
	require.Equal(t, 1, total, "clearing a rating counts")
	require.Empty(t, rows, "the list is capped, the count is not")
}
