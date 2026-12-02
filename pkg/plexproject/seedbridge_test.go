package plexproject

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plexseed"
)

// TestTheBridgeStampsOnlyCurrentRows: a media row whose stored seed key is
// its file's current old key takes the file's v2 key, every other key of
// its extra_data kept; a row with another key, and one whose file the
// library does not hold, are left as they are; a dry run writes nothing.
func TestTheBridgeStampsOnlyCurrentRows(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	section, loc := newSection(t, conn, "bridge", 1, "/data/bridge")
	row := func(uid, key string) int64 {
		t.Helper()
		extra := plexseed.ExtraData(map[string]string{FileUIDKey: uid, SeedKeyKey: key, ItemKeyKey: "item", plexseed.ProbeHashKey: "p1"})
		var id int64
		require.NoError(t, conn.QueryRow(ctx, `INSERT INTO media_items (library_section_id, section_location_id, created_at, updated_at, extra_data)
			VALUES ($1, $2, 1, 1, $3) RETURNING id`, section, loc, extra).Scan(&id))
		return id
	}
	current, stale, unknown := row("u-current", "old-a"), row("u-stale", "old-before"), row("u-unknown", "old-x")
	keys := map[string]SeedKeys{
		"u-current": {Old: "old-a", New: "v2:a"},
		"u-stale":   {Old: "old-b", New: "v2:b"},
	}
	extraOf := func(id int64) map[string]string {
		var extra string
		require.NoError(t, conn.QueryRow(ctx, `SELECT extra_data FROM media_items WHERE id = $1`, id).Scan(&extra))
		return extraMap(extra)
	}

	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	dry, err := BridgeSeedKeys(ctx, tx, keys, false)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	assert.GreaterOrEqual(t, dry.Rows, 3)
	assert.Equal(t, "old-a", extraOf(current)[SeedKeyKey], "a dry run writes nothing")

	tx, err = conn.Begin(ctx)
	require.NoError(t, err)
	rep, err := BridgeSeedKeys(ctx, tx, keys, true)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	assert.Equal(t, 1, rep.Stamped)
	assert.Equal(t, map[int64]SeedKeys{current: {Old: "old-a", New: "v2:a"}}, rep.Keys)
	got := extraOf(current)
	assert.Equal(t, "v2:a", got[SeedKeyKey])
	assert.Equal(t, "item", got[ItemKeyKey], "the other keys kept")
	assert.Equal(t, "p1", got[plexseed.ProbeHashKey])
	assert.Equal(t, "old-before", extraOf(stale)[SeedKeyKey], "a stale row is left for the reconcile")
	assert.Equal(t, "old-x", extraOf(unknown)[SeedKeyKey], "a row of a file the library lacks is left")
}

// TestARestoreUndoesTheBridge: a rollback puts the old key back on a row
// that still holds the v2 key the bridge wrote, and leaves one seeded
// since; a dry run writes nothing.
func TestARestoreUndoesTheBridge(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	section, loc := newSection(t, conn, "restore", 1, "/data/restore")
	row := func(uid, key string) int64 {
		t.Helper()
		var id int64
		require.NoError(t, conn.QueryRow(ctx, `INSERT INTO media_items (library_section_id, section_location_id, created_at, updated_at, extra_data)
			VALUES ($1, $2, 1, 1, $3) RETURNING id`, section, loc, plexseed.ExtraData(map[string]string{FileUIDKey: uid, SeedKeyKey: key, ItemKeyKey: "item"})).Scan(&id))
		return id
	}
	kept, reseeded := row("u-kept", "old-k"), row("u-reseeded", "old-r")
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	rep, err := BridgeSeedKeys(ctx, tx, map[string]SeedKeys{"u-kept": {Old: "old-k", New: "v2:k"}, "u-reseeded": {Old: "old-r", New: "v2:r"}}, true)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.Equal(t, 2, rep.Stamped)
	// The new reader seeds one of them again, with a new key.
	_, err = conn.Exec(ctx, `UPDATE media_items SET extra_data = $2 WHERE id = $1`, reseeded,
		plexseed.ExtraData(map[string]string{FileUIDKey: "u-reseeded", SeedKeyKey: "v2:r2", ItemKeyKey: "item"}))
	require.NoError(t, err)
	keyOf := func(id int64) string {
		var extra string
		require.NoError(t, conn.QueryRow(ctx, `SELECT extra_data FROM media_items WHERE id = $1`, id).Scan(&extra))
		return extraMap(extra)[SeedKeyKey]
	}

	tx, err = conn.Begin(ctx)
	require.NoError(t, err)
	dry, err := RestoreSeedKeys(ctx, tx, rep.Keys, false)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	assert.Equal(t, RestoreReport{Restored: 1, Moved: 1}, dry)
	assert.Equal(t, "v2:k", keyOf(kept), "a dry run writes nothing")

	tx, err = conn.Begin(ctx)
	require.NoError(t, err)
	_, err = RestoreSeedKeys(ctx, tx, rep.Keys, true)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	assert.Equal(t, "old-k", keyOf(kept), "the bridge's row takes its old key back")
	assert.Equal(t, "v2:r2", keyOf(reseeded), "a row seeded since is left")
}
