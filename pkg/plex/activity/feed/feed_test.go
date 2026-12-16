package feed_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plex/activity/feed"
	"github.com/mediactl/clusterplex/pkg/plex/bootstrap"
)

const testDSNEnv = "CLUSTERPLEX_TEST_POSTGRES_DSN"

func TestCursor(t *testing.T) {
	start, err := feed.ParseCursor("")
	require.NoError(t, err)
	assert.Equal(t, feed.Cursor{Changed: -1}, start, "the start is before a settings row that was never changed (0)")
	assert.Equal(t, "v0.s-1.0", start.String())

	c := feed.Cursor{View: 1063, Changed: 29656955, Setting: 4211}
	assert.Equal(t, "v1063.s29656955.4211", c.String())
	back, err := feed.ParseCursor(c.String())
	require.NoError(t, err)
	assert.Equal(t, c, back)
	again, err := feed.ParseCursor(start.String())
	require.NoError(t, err)
	assert.Equal(t, start, again)

	for _, bad := range []string{"v1", "1.s2.3", "v1.s2", "vx.s2.3", "v1.sx.3", "v1.s2.x", "v1.2.3"} {
		_, err := feed.ParseCursor(bad)
		assert.ErrorIs(t, err, feed.ErrCursor, bad)
	}
}

var (
	dbOnce sync.Once
	dbCfg  *pgx.ConnConfig
	dbErr  error
)

// plexDB is a database loaded with Plex's own schema, one for the package,
// as the seeder's and the projection's tests load it.
func plexDB(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv(testDSNEnv)
	if dsn == "" {
		t.Skipf("%s is not set", testDSNEnv)
	}
	ctx := context.Background()
	dbOnce.Do(func() {
		admin, err := pgx.ParseConfig(dsn)
		if dbErr = err; err != nil {
			return
		}
		conn, err := pgx.ConnectConfig(ctx, admin)
		if dbErr = err; err != nil {
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		var b [6]byte
		_, _ = rand.Read(b[:])
		name := "feed_" + hex.EncodeToString(b[:])
		if _, dbErr = conn.Exec(ctx, "CREATE DATABASE "+name); dbErr != nil {
			return
		}
		cfg := admin.Copy()
		cfg.Database = name
		cfg.RuntimeParams["search_path"] = "plex"
		quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
		dbErr = bootstrap.InitSchema(ctx, quiet, bootstrap.ConnectWith(cfg), "plex",
			filepath.Join("..", "..", "..", "..", "hack", "plex-postgresql", "schema"))
		dbCfg = cfg
	})
	require.NoError(t, dbErr)
	conn, err := pgx.ConnectConfig(ctx, dbCfg.Copy())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// library is Plex's rows for a film and a show: a special, a season of
// three episodes of which two have a file, and one of those deleted since.
type library struct {
	t    *testing.T
	conn *pgx.Conn
	// tag keeps this test's guids apart from another's in the one database.
	tag string
}

func newLibrary(t *testing.T) *library {
	t.Helper()
	var b [4]byte
	_, _ = rand.Read(b[:])
	l := &library{t: t, conn: plexDB(t), tag: hex.EncodeToString(b[:])}
	film := l.item(0, 1, l.guid("movie", "m1"), 0, 7_200_000, false)
	l.file(film)
	show := l.item(0, 2, l.guid("show", "s1"), 0, 0, false)
	specials := l.item(show, 3, l.guid("season", "se0"), 0, 0, false)
	l.file(l.item(specials, 4, l.guid("episode", "sp1"), 1, 0, false))
	season := l.item(show, 3, l.guid("season", "se1"), 1, 0, false)
	l.file(l.added(l.item(season, 4, l.guid("episode", "e1"), 1, 0, false), seasonAdded+100))
	l.file(l.added(l.item(season, 4, l.guid("episode", "e2"), 2, 0, false), seasonAdded))
	l.added(l.item(season, 4, l.guid("episode", "e3"), 3, 0, false), seasonAdded-300)         // announced, no file
	l.file(l.added(l.item(season, 4, l.guid("episode", "e4"), 4, 0, true), seasonAdded-200))  // deleted
	l.file(l.added(l.item(season, 4, l.guid("episode", "e2"), 2, 0, false), seasonAdded+200)) // a second copy of e2's row
	return l
}

// seasonAdded is when the first episode of season 1 that Plex still holds
// with a file was added.
const seasonAdded int64 = 1790600000

// added sets when Plex added item, and answers item.
func (l *library) added(item, at int64) int64 {
	l.t.Helper()
	_, err := l.conn.Exec(context.Background(), `UPDATE metadata_items SET added_at = $2 WHERE id = $1`, item, at)
	require.NoError(l.t, err)
	return item
}

// guid is one of Plex's guids, this test's own.
func (l *library) guid(typ, id string) string { return "plex://" + typ + "/" + l.tag + id }

func (l *library) item(parent int64, typ int, guid string, index int, duration int64, deleted bool) int64 {
	l.t.Helper()
	var (
		id  int64
		par any
		del any
	)
	if parent != 0 {
		par = parent
	}
	if deleted {
		del = int64(1790800000)
	}
	require.NoError(l.t, l.conn.QueryRow(context.Background(),
		`INSERT INTO metadata_items (parent_id, metadata_type, guid, index, duration, deleted_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, 1790800000, 1790800000) RETURNING id`,
		par, typ, guid, index, duration, del).Scan(&id))
	return id
}

func (l *library) file(item int64) {
	l.t.Helper()
	_, err := l.conn.Exec(context.Background(),
		`INSERT INTO media_items (metadata_item_id, created_at, updated_at) VALUES ($1, 1790800000, 1790800000)`, item)
	require.NoError(l.t, err)
}

// view inserts a play (viewType 0) or a mark (1); show is the row's own
// grandparent_guid, which Plex leaves empty on some.
func (l *library) view(account int64, guid string, metadataType int, show string, season, episode any, at int64, viewType int) int64 {
	l.t.Helper()
	var (
		id int64
		gp any
	)
	if show != "" {
		gp = show
	}
	require.NoError(l.t, l.conn.QueryRow(context.Background(),
		`INSERT INTO metadata_item_views (account_id, guid, metadata_type, grandparent_guid, parent_index, index, viewed_at, view_type)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
		account, guid, metadataType, gp, season, episode, at, viewType).Scan(&id))
	return id
}

type setting struct {
	rating                  any
	ratedAt, offset, lastAt int64
	count                   int
}

func (l *library) setting(account int64, guid string, changed int64, s setting) int64 {
	l.t.Helper()
	var id int64
	require.NoError(l.t, l.conn.QueryRow(context.Background(),
		`INSERT INTO metadata_item_settings (account_id, guid, rating, last_rated_at, view_offset, view_count, last_viewed_at, changed_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1790800000, 1790800000) RETURNING id`,
		account, guid, s.rating, s.ratedAt, s.offset, s.count, s.lastAt, changed).Scan(&id))
	return id
}

// The accounts are the test's own, so its rows are the only ones an
// account-filtered read answers whatever else the database holds.
func accounts(t *testing.T) (first, second int64) {
	t.Helper()
	var b [4]byte
	_, _ = rand.Read(b[:])
	n := int64(b[0])<<16 | int64(b[1])<<8 | int64(b[2])
	return 1_000_000 + n*2, 1_000_001 + n*2
}

// plain is a view without its row id, which the database chose.
func plain(vs []feed.View) []feed.View {
	out := make([]feed.View, len(vs))
	for i, v := range vs {
		v.ID = 0
		out[i] = v
	}
	return out
}

func f64(v float64) *float64 { return &v }

func TestReadAnswersAnAccountsPlaysMarksAndSettings(t *testing.T) {
	l := newLibrary(t)
	ctx := context.Background()
	a, b := accounts(t)
	film, show := l.guid("movie", "m1"), l.guid("show", "s1")
	e1, e2 := l.guid("episode", "e1"), l.guid("episode", "e2")
	airing := l.guid("episode", "live1")

	l.view(a, film, 1, "", nil, nil, 1790000100, 0)
	l.view(a, e1, 4, show, 1, 1, 1790000200, 0)
	l.view(a, e2, 4, "", 1, 2, 1790000300, 0) // no grandparent on the row: found through Plex's items
	l.view(a, airing, 4, "", nil, nil, 1790000400, 0)
	l.view(a, "tv.plex.xmltv://"+l.tag, 4, "", nil, nil, 1790000500, 0) // Live TV by its own guid
	l.view(a, "iva://api.internetvideoarchive.com/2.0/"+l.tag, 1, "", nil, nil, 1790000600, 0)
	l.view(b, film+"/edition/Extended", 1, "", nil, nil, 1790000700, 1)

	l.setting(a, film, 10, setting{count: 1, lastAt: 1790000100})
	l.setting(b, film+"/edition/Extended", 11, setting{rating: 8.0, ratedAt: 1790000800, count: 1, lastAt: 1790000700})
	l.setting(b, e2, 12, setting{offset: 600_000, lastAt: 1790000900})
	l.setting(b, l.guid("season", "se1"), 13, setting{count: 1})
	l.setting(b, show, 14, setting{rating: 0.0, ratedAt: 1790001000})
	l.setting(b, "plex://artist/"+l.tag, 15, setting{count: 3})
	l.setting(b, "iva://api.internetvideoarchive.com/2.0/"+l.tag, 16, setting{count: 1})

	start, err := feed.ParseCursor("")
	require.NoError(t, err)

	mine, err := feed.Read(ctx, l.conn, start, a, 0)
	require.NoError(t, err)
	assert.False(t, mine.More)
	assert.Equal(t, []feed.View{
		{Account: a, GUID: film, Type: feed.TypeMovie, Season: -1, Episode: -1, ViewedAt: 1790000100},
		{Account: a, GUID: e1, Type: feed.TypeEpisode, Show: show, Season: 1, Episode: 1, ViewedAt: 1790000200},
		{Account: a, GUID: e2, Type: feed.TypeEpisode, Show: show, Season: 1, Episode: 2, ViewedAt: 1790000300},
		{Account: a, GUID: airing, Type: feed.TypeEpisode, Season: -1, Episode: -1, ViewedAt: 1790000400},
	}, plain(mine.Views), "Plex's own items only, oldest first; an episode's show from the row or from Plex's items")
	assert.Equal(t, []feed.Setting{
		{Account: a, GUID: film, Type: feed.TypeMovie, Season: -1, Episode: -1, Duration: 7_200_000, ViewCount: 1, LastViewedAt: 1790000100, ChangedAt: 10},
	}, mine.Settings)
	assert.Equal(t, []feed.Show{{GUID: show, Seasons: []feed.Season{{Season: 0, Episodes: 1}, {Season: 1, Episodes: 2, AddedAt: seasonAdded}}}}, mine.Shows,
		"the episodes with a file that Plex still holds, each once, and when the first of them was added")

	theirs, err := feed.Read(ctx, l.conn, start, b, 0)
	require.NoError(t, err)
	assert.Equal(t, []feed.View{
		{Account: b, GUID: film + "/edition/Extended", Type: feed.TypeMovie, Season: -1, Episode: -1, ViewedAt: 1790000700, Marked: true},
	}, plain(theirs.Views))
	assert.Equal(t, []feed.Setting{
		{
			Account: b, GUID: film, Type: feed.TypeMovie, Season: -1, Episode: -1, Rating: f64(8), RatedAt: 1790000800,
			Duration: 7_200_000, ViewCount: 1, LastViewedAt: 1790000700, ChangedAt: 11,
		},
		{Account: b, GUID: e2, Type: feed.TypeEpisode, Show: show, Season: 1, Episode: 2, ViewOffset: 600_000, LastViewedAt: 1790000900, ChangedAt: 12},
		{Account: b, GUID: l.guid("season", "se1"), Type: feed.TypeSeason, Show: show, Season: 1, Episode: -1, ViewCount: 1, ChangedAt: 13},
		{Account: b, GUID: show, Type: feed.TypeShow, Season: -1, Episode: -1, ChangedAt: 14},
	}, theirs.Settings, "an edition's row is its film's; a rating of 0 is none; an artist's row is not answered")
	assert.Equal(t, []feed.Show{{GUID: show, Seasons: []feed.Season{{Season: 0, Episodes: 1}, {Season: 1, Episodes: 2, AddedAt: seasonAdded}}}}, theirs.Shows)

	// The cursor is past every row of Plex's own read, the artist's that
	// was not answered included; a row with another kind of guid is never
	// read, so the cursor need not pass it.
	after, err := feed.ParseCursor(theirs.Cursor)
	require.NoError(t, err)
	assert.Equal(t, int64(15), after.Changed)
	nothing, err := feed.Read(ctx, l.conn, after, b, 0)
	require.NoError(t, err)
	assert.Empty(t, nothing.Views)
	assert.Empty(t, nothing.Settings)
	assert.Empty(t, nothing.Shows)
	assert.Equal(t, theirs.Cursor, nothing.Cursor)

	// What happens next is all the next read answers: a play, and a
	// settings row Plex changed in place.
	l.view(b, e1, 4, show, 1, 1, 1790002000, 0)
	_, err = l.conn.Exec(ctx, `UPDATE metadata_item_settings SET view_count = 1, view_offset = 0, changed_at = 20 WHERE account_id = $1 AND guid = $2`, b, e2)
	require.NoError(t, err)
	next, err := feed.Read(ctx, l.conn, after, b, 0)
	require.NoError(t, err)
	assert.Equal(t, []feed.View{
		{Account: b, GUID: e1, Type: feed.TypeEpisode, Show: show, Season: 1, Episode: 1, ViewedAt: 1790002000},
	}, plain(next.Views))
	assert.Equal(t, []feed.Setting{
		{Account: b, GUID: e2, Type: feed.TypeEpisode, Show: show, Season: 1, Episode: 2, ViewCount: 1, LastViewedAt: 1790000900, ChangedAt: 20},
	}, next.Settings)
	assert.NotEqual(t, theirs.Cursor, next.Cursor)
}

func TestReadPagesToTheEndAndForEveryone(t *testing.T) {
	l := newLibrary(t)
	ctx := context.Background()
	a, b := accounts(t)
	film := l.guid("movie", "m1")
	var first int64
	for i := range 5 {
		id := l.view(a, film, 1, "", nil, nil, 1790000100+int64(i), 0)
		if i == 0 {
			first = id
		}
		l.setting(a, l.guid("movie", "x"+string(rune('a'+i))), 30, setting{count: 1}) // one change count, many rows
	}
	l.view(b, film, 1, "", nil, nil, 1790000900, 0)

	start, err := feed.ParseCursor("")
	require.NoError(t, err)
	var (
		views    []feed.View
		settings []feed.Setting
		reads    int
	)
	for at := start; ; {
		page, err := feed.Read(ctx, l.conn, at, a, 2)
		require.NoError(t, err)
		reads++
		require.LessOrEqual(t, len(page.Views), 2)
		require.LessOrEqual(t, len(page.Settings), 2)
		views, settings = append(views, page.Views...), append(settings, page.Settings...)
		next, err := feed.ParseCursor(page.Cursor)
		require.NoError(t, err)
		if !page.More {
			break
		}
		require.NotEqual(t, at, next, "a page with more to read moves the cursor")
		at = next
	}
	assert.Equal(t, 3, reads, "five rows of each table, two to a page")
	assert.Len(t, views, 5)
	assert.Len(t, settings, 5, "rows of one change count are told apart by their id")
	for i := 1; i < len(views); i++ {
		assert.Greater(t, views[i].ID, views[i-1].ID)
	}

	// Without an account the read is everyone's: both of this test's are
	// in it, past the first row it wrote.
	all, err := feed.Read(ctx, l.conn, feed.Cursor{View: first - 1, Changed: -1}, 0, feed.MaxLimit)
	require.NoError(t, err)
	seen := map[int64]int{}
	for _, v := range all.Views {
		seen[v.Account]++
	}
	assert.Equal(t, 5, seen[a])
	assert.Equal(t, 1, seen[b])
}
