package bootstrap

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ownedDatabase is an empty database owned by a role of its own that is no
// superuser, as Plex's is in a CloudNativePG Cluster: a Connect for that
// role with the manager's search path, and the server's superuser's
// configuration for the same database with the search path the operator
// gives a session it runs init SQL on.
func ownedDatabase(t *testing.T) (owner Connect, super *pgx.ConnConfig, role string) {
	t.Helper()
	admin := adminConfig(t)
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, admin)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "initsql_" + hex.EncodeToString(b[:])
	role = name + "_owner"
	for _, stmt := range []string{
		"CREATE ROLE " + role + " LOGIN PASSWORD 'owner'",
		"CREATE DATABASE " + name + " OWNER " + role,
	} {
		_, err = conn.Exec(ctx, stmt)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		c, err := pgx.ConnectConfig(context.Background(), admin)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
			_, _ = c.Exec(context.Background(), "DROP ROLE "+role)
			_ = c.Close(context.Background())
		}
	})

	super = admin.Copy()
	super.Database = name
	super.RuntimeParams["search_path"] = "pg_catalog"

	cfg := admin.Copy()
	cfg.Database, cfg.User, cfg.Password = name, role, "owner"
	cfg.RuntimeParams["search_path"] = "plex"
	return ConnectWith(cfg), super, role
}

// runAsTheOperator runs scripts as CloudNativePG runs the files of a
// Cluster's postInitApplicationSQLRefs (its pkg/management/postgres,
// initdb.go): as the superuser, on one session whose search path is pinned
// to pg_catalog and set to the default for the scripts, each file one batch
// that all happens or fails. It returns the session and the warnings the
// server raised.
func runAsTheOperator(t *testing.T, super *pgx.ConnConfig, scripts []InitScript) (*pgx.Conn, []string) {
	t.Helper()
	ctx := context.Background()
	var warnings []string
	cfg := super.Copy()
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		if n.Severity == "WARNING" {
			warnings = append(warnings, n.Message)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(ctx, operatorSearchPath)
	require.NoError(t, err)
	for _, s := range scripts {
		require.NoError(t, conn.PgConn().Exec(ctx, s.SQL).Close(), s.Name)
	}
	return conn, warnings
}

// operatorSearchPath is what the operator sets before a Cluster's scripts.
const operatorSearchPath = `SET search_path TO "$user", public`

// owners is who owns everything a load leaves, and what each table holds.
// fingerprint names the objects and counts the rows; this is the half of a
// load it cannot see, and the half that differs when a superuser ran it.
func owners(t *testing.T, ctx context.Context, conn *pgx.Conn, role string) []string {
	t.Helper()
	rows, err := conn.Query(ctx, `
SELECT 'schema ' || nspname || ' ' || pg_get_userbyid(nspowner) FROM pg_namespace
  WHERE nspname NOT LIKE 'pg\_%' AND nspname NOT IN ('information_schema', 'public')
UNION ALL SELECT 'relation ' || n.nspname || '.' || c.relname || ' ' || pg_get_userbyid(c.relowner)
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
UNION ALL SELECT 'function ' || n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ') ' || pg_get_userbyid(p.proowner)
  FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
  WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
UNION ALL SELECT 'operator ' || n.nspname || '.' || o.oprname || '(' || format_type(o.oprleft, NULL) || ', ' || format_type(o.oprright, NULL) || ') ' || pg_get_userbyid(o.oprowner)
  FROM pg_operator o JOIN pg_namespace n ON n.oid = o.oprnamespace
  WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
UNION ALL SELECT 'type ' || n.nspname || '.' || y.typname || ' ' || pg_get_userbyid(y.typowner)
  FROM pg_type y JOIN pg_namespace n ON n.oid = y.typnamespace
  WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
UNION ALL SELECT 'extension ' || e.extname || ' in ' || n.nspname || ' ' || pg_get_userbyid(e.extowner)
  FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE e.extname <> 'plpgsql'
ORDER BY 1`)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)

	rows, err = conn.Query(ctx, `SELECT table_schema, table_name FROM information_schema.tables
  WHERE table_type = 'BASE TABLE' AND table_schema NOT IN ('pg_catalog', 'information_schema')
  ORDER BY 1, 2`)
	require.NoError(t, err)
	type ref struct{ schema, table string }
	tables, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ref, error) {
		var x ref
		return x, r.Scan(&x.schema, &x.table)
	})
	require.NoError(t, err)
	for _, tb := range tables {
		var sum *string
		require.NoError(t, conn.QueryRow(ctx, "SELECT md5(string_agg(t::text, E'\\n' ORDER BY t::text)) FROM "+
			pgx.Identifier{tb.schema, tb.table}.Sanitize()+" t").Scan(&sum))
		if sum != nil {
			out = append(out, "content "+tb.schema+"."+tb.table+" "+*sum)
		}
	}
	// The two databases are two roles': each line names "the owner".
	for i := range out {
		out[i] = strings.ReplaceAll(out[i], role, "<owner>")
	}
	return out
}

func comment(t *testing.T, ctx context.Context, conn *pgx.Conn, schema string) string {
	t.Helper()
	var c *string
	require.NoError(t, conn.QueryRow(ctx,
		"SELECT obj_description(oid, 'pg_namespace') FROM pg_namespace WHERE nspname = $1", schema).Scan(&c))
	if c == nil {
		return ""
	}
	return *c
}

// The init SQL is for a server to run instead of the manager's first start,
// so it has to leave what that start leaves: every object, every row, and
// all of it the role's that Plex connects as, though the operator runs it as
// the superuser.
func TestInitSQLLeavesWhatInitSchemaLeaves(t *testing.T) {
	ctx := context.Background()
	scripts, err := InitSQL(schemaDir, "plex")
	require.NoError(t, err)

	started, _, startedRole := ownedDatabase(t)
	require.NoError(t, InitSchema(ctx, quiet, started, "plex", schemaDir))
	want, err := started(ctx)
	require.NoError(t, err)
	defer func() { _ = want.Close(ctx) }()

	_, super, role := ownedDatabase(t)
	got, warnings := runAsTheOperator(t, super, scripts)

	assert.Equal(t, fingerprint(t, ctx, want), fingerprint(t, ctx, got))
	assert.Equal(t, owners(t, ctx, want, startedRole), owners(t, ctx, got, role))

	// It passes over what the manager's start passes over, and nothing
	// else: the dump's two statements that always fail, and the column
	// types' transaction_timeout on a server before 17.
	failed := 0
	for _, w := range warnings {
		if strings.HasPrefix(w, PlexSchemaFile+" line ") {
			failed++
			continue
		}
		assert.True(t, strings.HasPrefix(w, ColumnTypesFile+" line ") && strings.Contains(w, "transaction_timeout"), w)
	}
	assert.Equal(t, 2, failed, warnings)

	// The session is left as it was found, for whatever script is next.
	var user, path, bodies string
	require.NoError(t, got.QueryRow(ctx, "SELECT current_user, current_setting('search_path'), current_setting('check_function_bodies')").
		Scan(&user, &path, &bodies))
	assert.Equal(t, super.User, user)
	assert.Equal(t, `"$user", public`, path)
	assert.Equal(t, "on", bodies)

	// And it says which scripts made the schema; a start that made it for
	// itself, with no declaration, says nothing.
	assert.Equal(t, revisionPrefix+InitRevision(scripts), comment(t, ctx, got, "plex"))
	assert.Empty(t, comment(t, ctx, want, "plex"))
}

// declare makes what the Database resource of a declared install makes.
func declare(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE SCHEMA IF NOT EXISTS plex`,
		`CREATE SCHEMA IF NOT EXISTS plex_fuzzy`,
		`CREATE SCHEMA IF NOT EXISTS clusterplex`,
		`CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA plex`,
		`CREATE EXTENSION IF NOT EXISTS unaccent WITH SCHEMA plex`,
		`CREATE EXTENSION IF NOT EXISTS fuzzystrmatch WITH SCHEMA plex_fuzzy`,
	} {
		_, err := conn.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
}

var shortWait = &declaredWait{attempts: 2, interval: 10 * time.Millisecond}

// A start on a declared database that came with its schema has nothing to
// do, and does nothing: a function dropped from it stays dropped, which a
// start that loaded the compatibility functions would have put back.
func TestADeclaredStartSendsNothingToADatabaseThatCameWithItsSchema(t *testing.T) {
	ctx := context.Background()
	scripts, err := InitSQL(schemaDir, "plex")
	require.NoError(t, err)
	owner, super, _ := ownedDatabase(t)
	_, _ = runAsTheOperator(t, super, scripts)
	conn, err := owner(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	declare(t, ctx, conn)

	has := func() bool {
		var n int
		require.NoError(t, conn.QueryRow(ctx,
			"SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public' AND p.proname = 'levenshtein'").Scan(&n))
		return n > 0
	}
	require.True(t, has(), "the compatibility functions make public.levenshtein")
	whole := fingerprint(t, ctx, conn)
	_, err = conn.Exec(ctx, "DROP FUNCTION public.levenshtein(text, text)")
	require.NoError(t, err)

	require.NoError(t, initSchema(ctx, quiet, owner, "plex", schemaDir, shortWait))
	assert.False(t, has(), "a start on this image's schema loads nothing")

	// The same database under an image whose schema files differ is
	// another revision's: that start prepares it, as every start did, and
	// leaves its own revision.
	_, err = conn.Exec(ctx, markStatement("plex", "an-older-image"))
	require.NoError(t, err)
	require.NoError(t, initSchema(ctx, quiet, owner, "plex", schemaDir, shortWait))
	assert.True(t, has(), "a start on another revision's schema prepares it")
	assert.Equal(t, revisionPrefix+InitRevision(scripts), comment(t, ctx, conn, "plex"))
	assert.Equal(t, whole, fingerprint(t, ctx, conn))

	// A start that is not declared knows no revision, and prepares the
	// schema whatever its comment says.
	_, err = conn.Exec(ctx, "DROP FUNCTION public.levenshtein(text, text)")
	require.NoError(t, err)
	require.NoError(t, InitSchema(ctx, quiet, owner, "plex", schemaDir))
	assert.True(t, has())
}

// A declared database that came without its tables -- a Cluster that was
// there before the init SQL was declared, or a Database added to one -- is
// loaded by the first start, as it always was, into the schemas the operator
// made; and that start leaves the revision, so the second has nothing to do.
func TestADeclaredStartLoadsADatabaseThatCameEmpty(t *testing.T) {
	ctx := context.Background()
	owner, _, role := ownedDatabase(t)
	conn, err := owner(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	declare(t, ctx, conn)

	require.NoError(t, initSchema(ctx, quiet, owner, "plex", schemaDir, shortWait))

	started, _, startedRole := ownedDatabase(t)
	require.NoError(t, InitSchema(ctx, quiet, started, "plex", schemaDir))
	want, err := started(ctx)
	require.NoError(t, err)
	defer func() { _ = want.Close(ctx) }()
	_, err = want.Exec(ctx, "CREATE SCHEMA clusterplex")
	require.NoError(t, err)

	assert.Equal(t, fingerprint(t, ctx, want), fingerprint(t, ctx, conn))
	assert.Equal(t, owners(t, ctx, want, startedRole), owners(t, ctx, conn, role))

	scripts, err := InitSQL(schemaDir, "plex")
	require.NoError(t, err)
	assert.Equal(t, revisionPrefix+InitRevision(scripts), comment(t, ctx, conn, "plex"))
}

// Under the switch cluster-plex creates no schema and no extension: they
// are the Database resource's. A database that lacks them is waited for, and
// then refused by name; nothing is made in it meanwhile.
func TestADeclaredStartWaitsForWhatIsDeclaredAndCreatesNoneOfIt(t *testing.T) {
	ctx := context.Background()
	owner, _, _ := ownedDatabase(t)
	conn, err := owner(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, "CREATE SCHEMA plex")
	require.NoError(t, err)
	_, err = conn.Exec(ctx, "CREATE EXTENSION unaccent WITH SCHEMA plex")
	require.NoError(t, err)

	err = initSchema(ctx, quiet, owner, "plex", schemaDir, shortWait)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "schema plex_fuzzy, schema clusterplex, extension pg_trgm, extension fuzzystrmatch")
	assert.NotContains(t, err.Error(), "schema plex,")
	assert.NotContains(t, err.Error(), "unaccent")
	assert.Equal(t, []string{
		"extension plpgsql", "extension unaccent", "function plex.unaccent(regdictionary, text)",
		"function plex.unaccent(text)", "function plex.unaccent_init(internal)", "function plex.unaccent_lexize(internal, internal, internal, internal)",
	},
		fingerprint(t, ctx, conn))

	// The operator is a moment behind the first pod, not absent: the wait
	// ends when the last of it is there.
	done := make(chan error, 1)
	go func() {
		done <- waitDeclared(ctx, quiet, conn, Declared("plex"), 200, 20*time.Millisecond)
	}()
	other, err := owner(ctx)
	require.NoError(t, err)
	defer func() { _ = other.Close(ctx) }()
	declare(t, ctx, other)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not see what was declared")
	}
}

func TestInitSQLIsOnlyForTheSchemaTheDumpNames(t *testing.T) {
	_, err := InitSQL(schemaDir, "library")
	require.ErrorContains(t, err, `"plex"`)
	require.ErrorContains(t, err, `"library"`)
}

func TestInitSQLHoldsNothingOfPsqls(t *testing.T) {
	scripts, err := InitSQL(schemaDir, "plex")
	require.NoError(t, err)
	names := make([]string, 0, len(scripts))
	for _, s := range scripts {
		names = append(names, s.Name)
		for line := range strings.SplitSeq(s.SQL, "\n") {
			assert.False(t, strings.HasPrefix(line, `\`), "%s: %s", s.Name, line)
		}
		assert.NotContains(t, strings.ToLower(s.SQL), "from stdin", s.Name)
	}
	assert.Equal(t, []string{
		"00-prepare.sql", "10-" + PlexSchemaFile, "20-" + SeedDataFile, "30-" + ColumnTypesFile,
		"40-" + CompatFunctionsFile, RevisionScript,
	}, names)

	// The dump's migration rows, which only psql could send, are there.
	src, err := os.ReadFile(filepath.Join(schemaDir, PlexSchemaFile))
	require.NoError(t, err)
	cmds, err := ParsePSQL(string(src))
	require.NoError(t, err)
	copies := 0
	for _, cmd := range cmds {
		if cmd.Copy == nil {
			continue
		}
		copies++
		first, _, _ := strings.Cut(string(cmd.Copy), "\n")
		field, _, _ := strings.Cut(first, "\t")
		assert.Contains(t, scripts[1].SQL, "('"+field+"'")
	}
	assert.Positive(t, copies, "the dump has the COPY this test is about")
}

func TestInitRevisionIsOfTheScriptsAndNotOfItself(t *testing.T) {
	scripts := []InitScript{{Name: "00-a.sql", SQL: "SELECT 1;"}, {Name: "10-b.sql", SQL: "SELECT 2;"}}
	r := InitRevision(scripts)
	assert.Len(t, r, 64)
	assert.Equal(t, r, InitRevision(append(scripts[:2:2], InitScript{Name: RevisionScript, SQL: "COMMENT"})))
	assert.NotEqual(t, r, InitRevision([]InitScript{scripts[0], {Name: "10-b.sql", SQL: "SELECT 3;"}}))
	assert.NotEqual(t, r, InitRevision([]InitScript{scripts[0], {Name: "10-c.sql", SQL: "SELECT 2;"}}))
	assert.NotEqual(t, r, InitRevision(scripts[:1]))
}

func TestCopyAsInsert(t *testing.T) {
	tests := []struct {
		name, sql, rows, want, err string
	}{
		{
			name: "columns and rows",
			sql:  "COPY plex.schema_migrations (version, rollback_sql, optimize_on_rollback, min_version) FROM stdin",
			rows: "1\t\\N\t\\N\t\\N\n20200113\tDROP TABLE 'a';\t0\t1.2\n",
			want: "INSERT INTO plex.schema_migrations (version, rollback_sql, optimize_on_rollback, min_version) VALUES\n" +
				"  ('1', NULL, NULL, NULL),\n  ('20200113', 'DROP TABLE ''a'';', '0', '1.2')",
		},
		{
			name: "no column list",
			sql:  "COPY plex.t FROM stdin",
			rows: "a\n",
			want: "INSERT INTO plex.t VALUES\n  ('a')",
		},
		{
			name: "escapes are COPY's, not SQL's",
			sql:  "COPY t (a, b) FROM stdin",
			rows: "tab\\there\tback\\\\slash \\\\N\nline\\nbreak\t\n",
			want: "INSERT INTO t (a, b) VALUES\n  ('tab\there', 'back\\slash \\N'),\n  ('line\nbreak', '')",
		},
		{name: "no rows is no statement", sql: "COPY t (a) FROM stdin", rows: ""},
		{name: "a format of its own", sql: "COPY t (a) FROM stdin WITH (FORMAT csv)", rows: "a\n", err: "cannot be written as an INSERT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := copyAsInsert(Command{SQL: tt.sql, Copy: []byte(tt.rows)})
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAStatementOfAScriptIsPassedOverWhenItFails(t *testing.T) {
	s := initScript{name: "10-x.sql", from: "x.sql", schema: "plex"}
	s.add(Command{Line: 7, SQL: "CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $clusterplex_sql$SELECT 1$clusterplex_sql$"})
	s.add(Command{Line: 9, SQL: "  "})
	body := s.body.String()
	assert.Equal(t, 1, strings.Count(body, "\n"), "an empty statement is none")
	// The statement holds the tag the wrapper would quote it in, so the
	// wrapper takes another.
	assert.Contains(t, body, "EXECUTE $clusterplex_sql1$CREATE FUNCTION")
	assert.Contains(t, body, "RAISE WARNING 'x.sql line 7: %', SQLERRM")

	strict := initScript{name: RevisionScript, schema: "plex", strict: true}
	strict.add(Command{Line: 1, SQL: "COMMENT ON SCHEMA plex IS 'x'"})
	assert.Equal(t, "COMMENT ON SCHEMA plex IS 'x';\n", strict.body.String())
}

// chartInitSQL is where the chart keeps the scripts, to render as the
// ConfigMap a Cluster's postInitApplicationSQLRefs name
// (charts/cluster-plex/templates/postgres-init-sql.yaml).
var chartInitSQL = filepath.Join("..", "..", "..", "charts", "cluster-plex", "files", "postgres-init-sql")

// recordInitSQLEnv, set to anything, rewrites the chart's scripts from the
// schema files instead of testing them: `make postgres-init-sql`.
const recordInitSQLEnv = "CLUSTERPLEX_RECORD_INIT_SQL"

// The chart ships the scripts as files, since Helm cannot make them: they
// have to be the ones this tree's schema files make, or a database the
// operator creates holds another revision than the image looks for, and the
// first start loads over it.
func TestTheChartsInitSQLIsWhatTheSchemaFilesMake(t *testing.T) {
	scripts, err := InitSQL(schemaDir, DumpSchema)
	require.NoError(t, err)
	if os.Getenv(recordInitSQLEnv) != "" {
		require.NoError(t, os.RemoveAll(chartInitSQL))
		require.NoError(t, os.MkdirAll(chartInitSQL, 0o755))
		for _, s := range scripts {
			require.NoError(t, os.WriteFile(filepath.Join(chartInitSQL, s.Name), []byte(s.SQL), 0o644))
		}
		t.Skipf("recorded %d scripts into %s", len(scripts), chartInitSQL)
	}
	entries, err := os.ReadDir(chartInitSQL)
	require.NoError(t, err, "run `make postgres-init-sql`")
	var have, want []string
	total := 0
	for _, e := range entries {
		have = append(have, e.Name())
	}
	for _, s := range scripts {
		want = append(want, s.Name)
		total += len(s.Name) + len(s.SQL)
		got, err := os.ReadFile(filepath.Join(chartInitSQL, s.Name))
		require.NoError(t, err, "run `make postgres-init-sql`")
		assert.Equal(t, s.SQL, string(got), "%s is not what the schema files make: run `make postgres-init-sql`", s.Name)
	}
	assert.Equal(t, want, have, "run `make postgres-init-sql`")
	// One ConfigMap holds them all, and a ConfigMap holds a mebibyte.
	assert.Less(t, total, 900<<10, "the scripts no longer fit one ConfigMap")
}

// Run is the start itself. Told the database is declared, it prepares it as
// one: a database that came with its schema keeps a function dropped from
// it, which the start of an undeclared database puts back.
func TestRunPreparesADeclaredDatabaseAsDeclared(t *testing.T) {
	ctx := context.Background()
	scripts, err := InitSQL(schemaDir, "plex")
	require.NoError(t, err)
	owner, super, _ := ownedDatabase(t)
	_, _ = runAsTheOperator(t, super, scripts)
	conn, err := owner(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	declare(t, ctx, conn)
	_, err = conn.Exec(ctx, "DROP FUNCTION public.levenshtein(text, text)")
	require.NoError(t, err)
	has := func() bool {
		var n int
		require.NoError(t, conn.QueryRow(ctx,
			"SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public' AND p.proname = 'levenshtein'").Scan(&n))
		return n > 0
	}

	o := Options{Connect: owner, Schema: "plex", SchemaDir: schemaDir, PlexDir: t.TempDir(), Declared: true}
	require.NoError(t, Run(ctx, quiet, o))
	assert.False(t, has())

	o.Declared = false
	require.NoError(t, Run(ctx, quiet, o))
	assert.True(t, has())
}

// The revision says every file was loaded. A start that could not run one
// of them at all -- the database went away between two files -- must not
// write it, or no later start would load what that one missed.
func TestADeclaredStartThatCouldNotRunAFileLeavesNoRevision(t *testing.T) {
	ctx := context.Background()
	scripts, err := InitSQL(schemaDir, "plex")
	require.NoError(t, err)
	owner, super, _ := ownedDatabase(t)
	_, _ = runAsTheOperator(t, super, scripts)
	conn, err := owner(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	declare(t, ctx, conn)
	_, err = conn.Exec(ctx, markStatement("plex", "an-older-image"))
	require.NoError(t, err)

	// The start's own session, then one for each file it runs: on a schema
	// that holds its tables, the compatibility functions alone.
	calls := 0
	failing := func(ctx context.Context) (*pgx.Conn, error) {
		if calls++; calls > 1 {
			return nil, assert.AnError
		}
		return owner(ctx)
	}
	require.NoError(t, initSchema(ctx, quiet, failing, "plex", schemaDir, shortWait))
	require.Equal(t, 2, calls, "the start ran one file, on a session of its own")
	assert.Equal(t, revisionPrefix+"an-older-image", comment(t, ctx, conn, "plex"))

	require.NoError(t, initSchema(ctx, quiet, owner, "plex", schemaDir, shortWait))
	assert.Equal(t, revisionPrefix+InitRevision(scripts), comment(t, ctx, conn, "plex"))
}

// A declared database whose tables are in a schema of another name has no
// init SQL and so no revision: every start prepares it, and none fails for
// the want of one.
func TestADeclaredStartInASchemaOfAnotherNameIsPreparedEveryTime(t *testing.T) {
	ctx := context.Background()
	owner, _, _ := ownedDatabase(t)
	conn, err := owner(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	for _, stmt := range []string{
		`CREATE SCHEMA media`, `CREATE SCHEMA plex_fuzzy`, `CREATE SCHEMA clusterplex`,
		`CREATE EXTENSION pg_trgm WITH SCHEMA media`, `CREATE EXTENSION unaccent WITH SCHEMA media`,
		`CREATE EXTENSION fuzzystrmatch WITH SCHEMA plex_fuzzy`,
	} {
		_, err := conn.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	// The schema files name plex themselves, so nothing of theirs lands in
	// media; what matters here is that the start runs them, twice.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, PlexSchemaFile), []byte("CREATE TABLE media.items (id bigint);\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, CompatFunctionsFile),
		[]byte("CREATE OR REPLACE FUNCTION media.starts() RETURNS int LANGUAGE sql AS 'SELECT 1';\n"), 0o644))
	has := func() bool {
		var n int
		require.NoError(t, conn.QueryRow(ctx,
			"SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'media' AND p.proname = 'starts'").Scan(&n))
		return n > 0
	}

	require.NoError(t, initSchema(ctx, quiet, owner, "media", dir, shortWait))
	require.True(t, has())
	assert.Empty(t, comment(t, ctx, conn, "media"))
	_, err = conn.Exec(ctx, "DROP FUNCTION media.starts()")
	require.NoError(t, err)
	require.NoError(t, initSchema(ctx, quiet, owner, "media", dir, shortWait))
	assert.True(t, has(), "the second start prepared the schema again")
}
