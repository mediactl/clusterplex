package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRow returns a fixed value or an error, standing in for a database row.
type fakeRow struct {
	file string
	err  error
}

func (f fakeRow) Scan(dest ...any) error {
	if f.err != nil {
		return f.err
	}
	if p, ok := dest[0].(*string); ok {
		*p = f.file
	}
	return nil
}

type fakeQuerier struct {
	row  Row
	sql  string
	args []any
}

func (f *fakeQuerier) QueryRow(_ context.Context, sql string, args ...any) Row {
	f.sql, f.args = sql, args
	return f.row
}

func TestPartFileReturnsThePathPlexRecorded(t *testing.T) {
	q := &fakeQuerier{row: fakeRow{file: "/media/Movies/Test (2020)/Test (2020).mp4"}}
	db := &DB{Querier: q}

	file, err := db.PartFile(context.Background(), "1")
	require.NoError(t, err)

	assert.Equal(t, "/media/Movies/Test (2020)/Test (2020).mp4", file)
	// The identifier travels as a bound parameter, never interpolated.
	assert.Contains(t, q.sql, "$1")
	assert.Equal(t, []any{int64(1)}, q.args)
}

func TestPartFileRejectsAnIdentifierThatIsNotANumber(t *testing.T) {
	db := &DB{Querier: &fakeQuerier{row: fakeRow{}}}
	for _, bad := range []string{"1; drop table media_parts", "abc", "", "-1", "1 or 1=1"} {
		_, err := db.PartFile(context.Background(), bad)
		require.Error(t, err, "part id %q", bad)
	}
}

func TestPartFileReportsAnUnknownPart(t *testing.T) {
	db := &DB{Querier: &fakeQuerier{row: fakeRow{err: ErrNoRows}}}
	_, err := db.PartFile(context.Background(), "99")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestPartFileSurfacesAQueryFailure(t *testing.T) {
	db := &DB{Querier: &fakeQuerier{row: fakeRow{err: errors.New("connection refused")}}}
	_, err := db.PartFile(context.Background(), "1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection refused")
}

func TestPartFileCachesSoASeekBurstDoesNotHitTheDatabaseRepeatedly(t *testing.T) {
	q := &fakeQuerier{row: fakeRow{file: "/media/a.mp4"}}
	db := &DB{Querier: q}

	first, err := db.PartFile(context.Background(), "1")
	require.NoError(t, err)
	q.row = fakeRow{file: "/media/changed.mp4"}
	second, err := db.PartFile(context.Background(), "1")
	require.NoError(t, err)

	assert.Equal(t, first, second)
}

func TestDSNBuildsAConnectionStringFromTheSettingsTheShimAlsoUses(t *testing.T) {
	cfg := Config{Host: "postgres", Port: 5432, Database: "plex", User: "plex", Password: "s3cret", SSLMode: "disable"}
	dsn := cfg.DSN()

	assert.Contains(t, dsn, "host=postgres")
	assert.Contains(t, dsn, "port=5432")
	assert.Contains(t, dsn, "dbname=plex")
	assert.Contains(t, dsn, "user=plex")
	assert.Contains(t, dsn, "sslmode=disable")
}

// A role's password is rotated under a running pod. The variable holds what
// the Secret did when the container started; the Secret's key, mounted, is
// rewritten by the kubelet, so the password is the file's each time one is
// asked for, and the variable's while the file holds none.
func TestThePasswordIsWhatItsFileHoldsWhenAConnectionIsOpened(t *testing.T) {
	file := filepath.Join(t.TempDir(), "password")
	cfg := Config{Host: "postgres", Port: 5432, Database: "plex", User: "plex", Password: "started", PasswordFile: file}
	holds := func(b string) { require.NoError(t, os.WriteFile(file, []byte(b), 0o600)) }
	driverTakes := func() string {
		// As every connection outside the pool is opened: the settings
		// rendered and parsed at that moment.
		parsed, err := pgx.ParseConfig(cfg.DSN())
		require.NoError(t, err)
		return parsed.Password
	}

	assert.Equal(t, "started", driverTakes(), "a Secret volume not synced yet: the variable stands")
	holds("one")
	assert.Equal(t, "one", driverTakes())
	holds("two\n")
	assert.Equal(t, "two", driverTakes(), "rotated: the next connection has it, less a file's line ending")
	holds(" p w \r\n")
	assert.Equal(t, " p w ", driverTakes(), "only the line ending goes")
	holds("\n")
	assert.Equal(t, "started", driverTakes(), "an empty file holds no password")

	assert.Equal(t, "started", Config{Password: "started"}.CurrentPassword(), "no file named")
}

// The password was written into the connection string bare, where a value
// ends at a space and a backslash escapes what follows: a generated password
// holding either reached the driver as another password, or as no
// connection string at all. Held against the driver's own parser.
func TestDSNCarriesAnyPasswordToTheDriverAsItIs(t *testing.T) {
	for _, password := range []string{
		"s3cret",
		"two words",
		" leading and trailing ",
		`back\slash`,
		`ends in a backslash\`,
		"it's quoted",
		"a=b host=elsewhere",
		// External Secrets' Password generator's symbols, all of them.
		"~!@#$%^&*()_+`-={}|[]\\:\"<>?,./",
	} {
		cfg := Config{Host: "postgres", Port: 5432, Database: "plex", User: "plex", Password: password, Schema: "plex"}
		parsed, err := pgx.ParseConfig(cfg.DSN())
		require.NoError(t, err, "password %q", password)
		assert.Equal(t, password, parsed.Password)
		assert.Equal(t, "postgres", parsed.Host, "what follows the password is still read as itself")
		assert.Equal(t, "plex", parsed.RuntimeParams["search_path"])
	}
}

func TestConfigDoesNotPrintThePassword(t *testing.T) {
	// Config is logged at startup, and the password must not travel with it.
	cfg := Config{Host: "postgres", Port: 5432, Database: "plex", User: "plex", Password: "s3cret"}
	assert.NotContains(t, cfg.String(), "s3cret")
	assert.Contains(t, cfg.String(), "postgres")
}

func TestConfigReportsWhenItIsIncomplete(t *testing.T) {
	full := Config{Host: "h", Port: 5432, Database: "plex", User: "plex", Schema: "public"}
	require.Error(t, Config{Port: 5432, Database: "plex", User: "plex", Schema: "public"}.Validate(), "host is required")
	require.Error(t, Config{Host: "h", Port: 5432, User: "plex", Schema: "public"}.Validate(), "database is required")
	require.Error(t, Config{Host: "h", Port: 5432, Database: "plex", Schema: "public"}.Validate(), "user is required")
	require.NoError(t, full.Validate())
}

func TestAnEmptySchemaIsRejected(t *testing.T) {
	// It is not a fallback to the default search path. The shim interpolates it
	// into "SET search_path TO <schema>, public" whatever it holds, so an empty
	// one is a syntax error on every connection Plex opens.
	err := Config{Host: "h", Port: 5432, Database: "plex", User: "plex"}.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "schema")
}
