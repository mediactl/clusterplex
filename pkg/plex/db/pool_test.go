package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

// Query returns every row of a statement, for the reads one row at a time
// cannot serve: the projection's reconcile lists a whole section.
func TestQueryReturnsEveryRow(t *testing.T) {
	dsn := os.Getenv("CLUSTERPLEX_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("CLUSTERPLEX_TEST_POSTGRES_DSN is not set")
	}
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	p, err := Open(context.Background(), Config{
		Host: cfg.Host, Port: int(cfg.Port), Database: cfg.Database,
		User: cfg.User, Password: cfg.Password, Schema: "public",
	})
	require.NoError(t, err)
	t.Cleanup(p.Close)

	rows, err := p.Query(context.Background(), "SELECT n FROM generate_series(1, 3) AS g(n) ORDER BY n")
	require.NoError(t, err)
	defer rows.Close()
	var got []int
	for rows.Next() {
		var n int
		require.NoError(t, rows.Scan(&n))
		got = append(got, n)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []int{1, 2, 3}, got)
}

// A pool given the password's file follows a role whose password is
// changed under it, with no new pool: the server takes the new password
// first (CloudNativePG sets it within a second of the Secret changing, the
// kubelet rewrites the file a minute or so later), and the connections
// opened in between are refused. One opened after the file changed is not.
// The new password holds a backslash, a space and a quote, which a
// generated one may.
func TestAPoolFollowsItsPasswordsFileThroughARotation(t *testing.T) {
	dsn := os.Getenv("CLUSTERPLEX_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("CLUSTERPLEX_TEST_POSTGRES_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })

	// A role of the test's own: the one the suite connects as is shared.
	role := fmt.Sprintf("rotated_%d", time.Now().UnixNano())
	const first, second = "the-first-one", `r0t\ated p'w+`
	_, err = admin.Exec(ctx, fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s'`, role, first))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = $1`, role)
		_, _ = admin.Exec(context.Background(), `DROP ROLE IF EXISTS `+role)
	})

	file := filepath.Join(t.TempDir(), "password")
	holds := func(password string) {
		t.Helper()
		// As the kubelet does it: the new file whole, then renamed over.
		require.NoError(t, os.WriteFile(file+".next", []byte(password), 0o600))
		require.NoError(t, os.Rename(file+".next", file))
	}
	holds(first)

	at := admin.Config()
	cfg := Config{
		Host: at.Host, Port: int(at.Port), Database: at.Database, Schema: "public",
		User: role, Password: "what the environment held at start", PasswordFile: file,
	}
	if _, err := pgx.Connect(ctx, Config{
		Host: cfg.Host, Port: cfg.Port, Database: cfg.Database, Schema: "public",
		User: role, Password: "not the password",
	}.DSN()); err == nil {
		t.Skip("this server asks no password of a connection from here: nothing to prove against it")
	}
	p, err := Open(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(p.Close)
	require.NoError(t, p.Ping(ctx), "the file's password, not the environment's, opens the first connection")

	// The server takes the new password, and the sessions the pool holds
	// end, as they do at a failover.
	_, err = admin.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s PASSWORD $pw$%s$pw$`, role, second))
	require.NoError(t, err)
	_, err = admin.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = $1`, role)
	require.NoError(t, err)

	refused := func() bool {
		var last error
		for range 5 { // a session the server ended is found dead on use, once each
			if last = p.Ping(ctx); last == nil {
				return false
			}
			var pe *pgconn.PgError
			if errors.As(last, &pe) && pe.Code == "28P01" {
				return true
			}
		}
		t.Fatalf("neither connected nor refused for its password: %v", last)
		return false
	}
	require.True(t, refused(), "the file still holds the old password: the server refuses it")

	holds(second)
	require.NoError(t, p.Ping(ctx), "the file changed: the next connection is opened with what it holds now")
	n, err := p.Count(ctx, `SELECT count(*)::int FROM pg_stat_activity WHERE usename = $1`, role)
	require.NoError(t, err)
	require.Positive(t, n)
}
