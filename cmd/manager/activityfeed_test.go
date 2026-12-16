package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plex/activity/feed"
	"github.com/mediactl/clusterplex/pkg/plex/bootstrap"
	plexdb "github.com/mediactl/clusterplex/pkg/plex/db"
)

func activityFeed(t *testing.T, m *Manager, query, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, ActivityPath+query, nil)
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
	rec := httptest.NewRecorder()
	m.probeHandler().ServeHTTP(rec, req)
	return rec
}

func TestTheActivityFeedRefusesWhatItCannotAnswer(t *testing.T) {
	tests := []struct {
		name  string
		query string
		token bool
		want  int
	}{
		{"no token", "", false, http.StatusUnauthorized},
		{"a cursor no page answered", "?after=yesterday", true, http.StatusBadRequest},
		{"an account that is no id", "?account=owner", true, http.StatusBadRequest},
		{"account 0 is nobody", "?account=0", true, http.StatusBadRequest},
		{"a limit of nothing", "?limit=0", true, http.StatusBadRequest},
		{"a limit that is no number", "?limit=all", true, http.StatusBadRequest},
		{"no library database", "?after=v1.s2.3&account=1&limit=10", true, http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestManager()
			m.tokenValid = func(context.Context, string) bool { return tt.token }
			assert.Equal(t, tt.want, activityFeed(t, m, tt.query, "secret").Code)
		})
	}
}

func TestTheActivityFeedOnlyReads(t *testing.T) {
	m := newTestManager()
	m.tokenValid = func(context.Context, string) bool { return true }
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := httptest.NewRecorder()
		m.probeHandler().ServeHTTP(rec, httptest.NewRequest(method, ActivityPath, nil))
		assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, method)
	}
}

// TestTheActivityFeedAnswersAPage reads through the route what the feed's
// own tests read through the package, on Plex's schema.
func TestTheActivityFeedAnswersAPage(t *testing.T) {
	dsn := os.Getenv("CLUSTERPLEX_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("CLUSTERPLEX_TEST_POSTGRES_DSN is not set")
	}
	ctx := context.Background()
	admin, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	conn, err := pgx.ConnectConfig(ctx, admin)
	require.NoError(t, err)
	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "activityfeed_" + hex.EncodeToString(b[:])
	_, err = conn.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	require.NoError(t, conn.Close(ctx))
	cfg := admin.Copy()
	cfg.Database = name
	cfg.RuntimeParams["search_path"] = "plex"
	require.NoError(t, bootstrap.InitSchema(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), bootstrap.ConnectWith(cfg), "plex",
		filepath.Join("..", "..", "hack", "plex-postgresql", "schema")))
	conn, err = pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for i, account := range []int64{1, 1, 916759639} {
		_, err = conn.Exec(ctx, `INSERT INTO metadata_item_views (account_id, guid, metadata_type, viewed_at, view_type)
			VALUES ($1, $2, 1, $3, 0)`, account, "plex://movie/aa"+strconv.Itoa(i), 1790000100+i)
		require.NoError(t, err)
	}
	_, err = conn.Exec(ctx, `INSERT INTO metadata_item_settings (account_id, guid, rating, last_rated_at, view_count, changed_at)
		VALUES (916759639, 'plex://movie/aa2', 9, 1790000900, 1, 7)`)
	require.NoError(t, err)

	pool, err := plexdb.Open(ctx, plexdb.Config{
		Host: cfg.Host, Port: int(cfg.Port), Database: name, User: cfg.User, Password: cfg.Password, Schema: "plex",
	})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	m := newTestManager()
	m.tokenValid = func(context.Context, string) bool { return true }
	m.pool = pool

	read := func(query string) feed.Page {
		rec := activityFeed(t, m, query, "secret")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		var page feed.Page
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		return page
	}
	all := read("")
	require.Len(t, all.Views, 3)
	require.Len(t, all.Settings, 1)
	assert.InEpsilon(t, 9.0, *all.Settings[0].Rating, 0.001)
	assert.False(t, all.More)

	first := read("?limit=2")
	require.Len(t, first.Views, 2)
	assert.True(t, first.More)
	rest := read("?limit=2&after=" + first.Cursor)
	require.Len(t, rest.Views, 1, "the page after the cursor a page answered")
	assert.Empty(t, rest.Settings)
	assert.False(t, rest.More)
	assert.Equal(t, all.Cursor, rest.Cursor)

	theirs := read("?account=916759639")
	require.Len(t, theirs.Views, 1)
	assert.Equal(t, int64(916759639), theirs.Views[0].Account)
	assert.JSONEq(t, `[]`, string(mustJSON(t, read("?after="+all.Cursor).Views)), "an empty page is an empty list, never null")
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}
