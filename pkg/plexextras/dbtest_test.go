package plexextras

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
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plex/bootstrap"
)

const testDSNEnv = "CLUSTERPLEX_TEST_POSTGRES_DSN"

var (
	dbOnce sync.Once
	dbCfg  *pgx.ConnConfig
	dbErr  error
)

// plexDB is one database loaded with Plex's schema for the whole package,
// with the store's own tables in it (the projection's tests do the same).
// Each test uses its own section and its own source, so its rows never
// meet another test's.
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
		name := "plexextras_" + hex.EncodeToString(b[:])
		if _, dbErr = conn.Exec(ctx, "CREATE DATABASE "+name); dbErr != nil {
			return
		}
		cfg := admin.Copy()
		cfg.Database = name
		cfg.RuntimeParams["search_path"] = "plex"
		quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
		if dbErr = bootstrap.InitSchema(ctx, quiet, bootstrap.ConnectWith(cfg), "plex",
			filepath.Join("..", "..", "hack", "plex-postgresql", "schema")); dbErr != nil {
			return
		}
		dbCfg = cfg
		c, err := pgx.ConnectConfig(ctx, cfg.Copy())
		if dbErr = err; err != nil {
			return
		}
		defer func() { _ = c.Close(ctx) }()
		dbErr = (&Store{DB: c}).Ensure(ctx)
	})
	require.NoError(t, dbErr)
	conn, err := pgx.ConnectConfig(ctx, dbCfg.Copy())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// newSection inserts a library section, as provisioning leaves one.
func newSection(t *testing.T, conn *pgx.Conn, name string, typ int) int64 {
	t.Helper()
	var section int64
	require.NoError(t, conn.QueryRow(context.Background(), `INSERT INTO library_sections (name, section_type, agent, scanner, language, created_at, updated_at, uuid)
		VALUES ($1, $2, 'tv.plex.agents.custom.example', 'Plex Movie', 'en', 1790800000, 1790800000, $1) RETURNING id`,
		name, typ).Scan(&section))
	return section
}

// newRow inserts a metadata_items row of a type under a guid, as the
// projection and Plex's refresh leave one, and returns its id.
func newRow(t *testing.T, conn *pgx.Conn, section int64, typ int, guid, title string) int64 {
	t.Helper()
	var id int64
	require.NoError(t, conn.QueryRow(context.Background(), `INSERT INTO metadata_items (library_section_id, metadata_type, guid, title, added_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 1790800000, 1790800000, 1790800000) RETURNING id`, section, typ, guid, title).Scan(&id))
	return id
}

// ratings reads a row's two rating columns, nil for NULL.
func ratings(t *testing.T, conn *pgx.Conn, id int64) (critic, audience *float64) {
	t.Helper()
	require.NoError(t, conn.QueryRow(context.Background(),
		"SELECT rating, audience_rating FROM metadata_items WHERE id = $1", id).Scan(&critic, &audience))
	return critic, audience
}

// refresh does to a row what a metadata refresh by PMS does to its
// ratings: both set to NULL (a stock PMS 1.43.5.11079, 2026-11-27).
func refresh(t *testing.T, conn *pgx.Conn, id int64) {
	t.Helper()
	_, err := conn.Exec(context.Background(), "UPDATE metadata_items SET rating = NULL, audience_rating = NULL WHERE id = $1", id)
	require.NoError(t, err)
}

func f(v float64) *float64 { return &v }

// source is a pusher's set of its own for a test.
func source(t *testing.T) string {
	t.Helper()
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "t-" + hex.EncodeToString(b[:])
}
