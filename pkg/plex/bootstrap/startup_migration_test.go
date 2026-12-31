package bootstrap

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A database made before 2026-12-31 is brought to what the schema files make
// now by the next Plex to start on it (pg_compat_functions.sql), while the
// others, in a rolling restart, still run on it: a statement one of them
// prepared before keeps answering.
func TestAStartBringsAnOlderDatabaseUpToDateUnderARunningPlex(t *testing.T) {
	ctx := context.Background()
	connect, _ := freshDatabase(t)
	require.NoError(t, InitSchema(ctx, quiet, connect, "plex", schemaDir))
	running, err := connect(ctx)
	require.NoError(t, err)
	defer func() { _ = running.Close(ctx) }()

	for _, stmt := range []string{
		"DROP COLLATION plex.icu_root",
		"CREATE COLLATION plex.icu_root (provider = icu, locale = 'und')",
		"ALTER TABLE plex.accounts ALTER COLUMN auto_select_subtitle SET DEFAULT 1, ALTER COLUMN auto_select_audio SET DEFAULT 1",
		"INSERT INTO plex.accounts (id, name, auto_select_subtitle, auto_select_audio) VALUES (77, 'kept', 1, 1)",
		"INSERT INTO plex.tags (tag, tag_type) VALUES ('Zz 10', 77), ('Zz 2', 77)",
	} {
		_, err = running.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	const sorted = "SELECT tag FROM plex.tags WHERE tag_type = 77 ORDER BY tag COLLATE plex.icu_root"
	titles := func(conn *pgx.Conn, sql string) []string {
		rows, err := conn.Query(ctx, sql)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return out
	}
	// One prepared and run, one prepared and not run yet.
	for _, name := range []string{"ran", "waiting"} {
		_, err = running.Prepare(ctx, name, sorted)
		require.NoError(t, err)
	}
	require.Equal(t, []string{"Zz 10", "Zz 2"}, titles(running, "ran"))

	// Two starts: the second finds nothing to do.
	for range 2 {
		require.NoError(t, InitSchema(ctx, quiet, connect, "plex", schemaDir))
		assert.Len(t, titles(running, "ran"), 2)
		assert.Len(t, titles(running, "waiting"), 2)

		started, err := connect(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{"Zz 2", "Zz 10"}, titles(started, sorted))
		assert.Equal(t, []string{"0", "0"}, titles(started, `SELECT column_default FROM information_schema.columns
			WHERE table_schema = 'plex' AND table_name = 'accounts' AND column_name LIKE 'auto_select%'`))
		var kept int
		require.NoError(t, started.QueryRow(ctx, "SELECT auto_select_subtitle + auto_select_audio FROM plex.accounts WHERE id = 77").Scan(&kept))
		assert.Equal(t, 2, kept, "an account that exists keeps its setting")
		require.NoError(t, started.Close(ctx))
	}
}
