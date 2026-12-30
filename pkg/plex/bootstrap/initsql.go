package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// InitScript is one script of the library's schema as a PostgreSQL server
// can be given it: plain SQL, with nothing of psql's in it.
type InitScript struct {
	// Name orders the scripts, and says which file one was made from.
	Name string
	SQL  string
}

// RevisionScript is the name of the last script InitSQL returns, which
// writes the revision of the ones before it.
const RevisionScript = "90-revision.sql"

// InitSQL is what InitSchema does to an empty database, written down as
// scripts: the schema and the extensions it makes first, then the dump, the
// seed rows, the column types and the compatibility functions, each file a
// script of its own, and last the revision of them all as the schema's
// comment.
//
// It is for a server that makes the database to run instead of the first
// pod: a CloudNativePG Cluster's bootstrap.initdb.postInitApplicationSQLRefs.
// The operator runs each script once, when it creates the database, as the
// superuser, as one batch that all happens or leaves no Cluster. So a script
// does three things InitSchema leaves to its session and to psql's habits:
//
//   - it runs as the database's owner, so what it makes is the role's that
//     Plex connects as, and on the search path that role's connections have;
//   - a statement that fails is passed over with a warning, as psql passes
//     over one without ON_ERROR_STOP and as RunFile does: the dump has two
//     that always fail, harmlessly, and a batch that stopped at them would
//     leave no database at all;
//   - the rows of a COPY FROM stdin, which only psql can send, are an INSERT.
//
// The dump names its schema itself, so schema is the one it names: InitSQL
// says so when it is asked for another.
func InitSQL(dir, schema string) ([]InitScript, error) {
	if schema != DumpSchema {
		return nil, fmt.Errorf("the schema file makes its tables in %q: init SQL cannot make them in %q", DumpSchema, schema)
	}
	prepare := initScript{name: "00-prepare.sql", from: "the manager's start", schema: schema}
	for i, stmt := range prepareStatements(schema) {
		prepare.add(Command{Line: i + 1, SQL: stmt})
	}
	out := []InitScript{prepare.render()}
	for _, f := range []struct {
		prefix, file string
		optional     bool
	}{
		{"10", PlexSchemaFile, false},
		{"20", SeedDataFile, true},
		{"30", ColumnTypesFile, true},
		{"40", CompatFunctionsFile, true},
	} {
		src, err := os.ReadFile(filepath.Join(dir, f.file))
		if errors.Is(err, os.ErrNotExist) && f.optional {
			continue
		}
		if err != nil {
			return nil, err
		}
		cmds, err := ParsePSQL(string(src))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.file, err)
		}
		s := initScript{name: f.prefix + "-" + f.file, from: f.file, schema: schema}
		for _, cmd := range cmds {
			if cmd.Meta != "" {
				continue
			}
			if cmd.Copy != nil {
				insert, err := copyAsInsert(cmd)
				if err != nil {
					return nil, fmt.Errorf("%s line %d: %w", f.file, cmd.Line, err)
				}
				cmd = Command{Line: cmd.Line, SQL: insert}
			}
			s.add(cmd)
		}
		out = append(out, s.render())
	}
	revision := InitRevision(out)
	mark := initScript{name: RevisionScript, from: "the scripts before it", schema: schema, strict: true}
	mark.add(Command{Line: 1, SQL: markStatement(schema, revision)})
	return append(out, mark.render()), nil
}

// DumpSchema is the schema the schema file makes Plex's tables in.
const DumpSchema = "plex"

// prepareStatements are what InitSchema runs before any file.
//
// Each may fail for want of privilege on a database an administrator
// prepared already, which the upstream script tolerates too.
//
// fuzzystrmatch (owner, 2026-11-16: "cluster-plex should just enable
// fuzzystrmatch on the postgresql server") is voice search's edit
// distance: PMS orders GET /hubs/search/voice by LEVENSHTEIN(query,
// title), which the compatibility functions answer with
// public.levenshtein(text, text), a case-insensitive wrapper over the
// extension's C function, or a slow PL/pgSQL one when the extension is
// not there. It goes in a schema of its own because its own
// levenshtein(text, text) has the wrapper's signature. Like pg_trgm it is
// a trusted extension, which the database's owner may create.
func prepareStatements(schema string) []string {
	return []string{
		"CREATE SCHEMA IF NOT EXISTS " + pgx.Identifier{schema}.Sanitize(),
		"CREATE EXTENSION IF NOT EXISTS pg_trgm",
		"CREATE SCHEMA IF NOT EXISTS " + pgx.Identifier{FuzzySchema}.Sanitize(),
		"CREATE EXTENSION IF NOT EXISTS fuzzystrmatch WITH SCHEMA " + pgx.Identifier{FuzzySchema}.Sanitize(),
	}
}

// InitRevision names what scripts make: the hash of their names and text,
// the revision script left out. A database whose schema holds it was made
// by these scripts, or brought to them by InitSchema.
func InitRevision(scripts []InitScript) string {
	h := sha256.New()
	for _, s := range scripts {
		if s.Name == RevisionScript {
			continue
		}
		_, _ = fmt.Fprintf(h, "%s\n%d\n%s\n", s.Name, len(s.SQL), s.SQL)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// revisionPrefix begins the comment of a schema that holds a revision.
const revisionPrefix = "clusterplex/schema-revision="

func markStatement(schema, revision string) string {
	return "COMMENT ON SCHEMA " + pgx.Identifier{schema}.Sanitize() + " IS '" + revisionPrefix + revision + "'"
}

// marked reports whether schema is there and holds revision.
func marked(ctx context.Context, conn *pgx.Conn, schema, revision string) (bool, error) {
	var comment *string
	err := conn.QueryRow(ctx,
		"SELECT pg_catalog.obj_description(oid, 'pg_namespace') FROM pg_catalog.pg_namespace WHERE nspname = $1", schema).Scan(&comment)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	return comment != nil && *comment == revisionPrefix+revision, nil
}

// initScript builds one script.
type initScript struct {
	name, from, schema string
	// strict leaves a failing statement to fail the script: the revision
	// must not be passed over.
	strict bool
	body   strings.Builder
}

// asOwner makes the session the database's owner's. CloudNativePG runs init
// SQL as the superuser, and what the superuser makes would be the
// superuser's: Plex's role could then not alter its own tables. The role is
// read from the database, so the script names none. It keeps the search path
// it found, for asFound.
const asOwner = `DO $clusterplex$ BEGIN
  PERFORM pg_catalog.set_config('clusterplex.found_search_path', pg_catalog.current_setting('search_path'), false);
  EXECUTE pg_catalog.format('SET ROLE %I', (SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()));
END $clusterplex$;
`

// asFound leaves the session as the script found it. The operator runs a
// Cluster's scripts one after another on one session, and what a script sets
// stays set for the next: the dump empties the search path and turns off the
// checking of function bodies, for itself.
const asFound = `RESET ROLE;
DO $clusterplex$ DECLARE found text := pg_catalog.current_setting('clusterplex.found_search_path'); BEGIN
  RESET ALL;
  PERFORM pg_catalog.set_config('search_path', found, false);
END $clusterplex$;
`

func (s *initScript) add(cmd Command) {
	stmt := strings.TrimSpace(cmd.SQL)
	if stmt == "" {
		return
	}
	if s.strict {
		s.body.WriteString(stmt + ";\n")
		return
	}
	do, sql := dollarTagFor(stmt, "clusterplex_do"), dollarTagFor(stmt, "clusterplex_sql")
	fmt.Fprintf(&s.body, "DO %[1]s BEGIN EXECUTE %[2]s%[3]s%[2]s; EXCEPTION WHEN OTHERS THEN RAISE WARNING '%[4]s line %[5]d: %%', SQLERRM; END %[1]s;\n",
		do, sql, stmt, strings.ReplaceAll(s.from, "'", "''"), cmd.Line)
}

func (s *initScript) render() InitScript {
	var b strings.Builder
	b.WriteString("-- Made from " + s.from + " by cluster-plex (pkg/plex/bootstrap.InitSQL). Do not edit:\n")
	b.WriteString("-- it is what the manager's own start sends an empty database, for the server\n")
	b.WriteString("-- that makes the database to run instead.\n")
	b.WriteString(asOwner)
	// The search path of the manager's own sessions, which a statement that
	// names no schema is written for.
	b.WriteString("SET search_path TO " + pgx.Identifier{s.schema}.Sanitize() + ";\n")
	b.WriteString(s.body.String())
	b.WriteString(asFound)
	return InitScript{Name: s.name, SQL: b.String()}
}

// dollarTagFor is a dollar-quote tag, base or base with a number after it,
// that stmt does not hold.
func dollarTagFor(stmt, base string) string {
	tag := "$" + base + "$"
	for i := 1; strings.Contains(stmt, tag); i++ {
		tag = fmt.Sprintf("$%s%d$", base, i)
	}
	return tag
}

// copyHead is a COPY FROM stdin's table and column list.
var copyHead = regexp.MustCompile(`(?is)^\s*COPY\s+(\S+)\s*(\([^)]*\))?\s+FROM\s+stdin\s*$`)

// copyAsInsert is a COPY FROM stdin and its rows as the INSERT that writes
// the same rows. Only psql can send a COPY's rows; a server given a script
// cannot. The rows are COPY's text format, which is all pg_dump writes: a
// COPY with options of its own is refused, since its rows may be anything.
func copyAsInsert(cmd Command) (string, error) {
	m := copyHead.FindStringSubmatch(cmd.SQL)
	if m == nil {
		return "", fmt.Errorf("a COPY that is not `COPY table (columns) FROM stdin` cannot be written as an INSERT: %.60q", cmd.SQL)
	}
	data := strings.TrimRight(string(cmd.Copy), "\n")
	if data == "" {
		return "", nil
	}
	var rows []string
	for line := range strings.SplitSeq(data, "\n") {
		fields := strings.Split(strings.TrimSuffix(line, "\r"), "\t")
		for i, f := range fields {
			fields[i] = copyField(f)
		}
		rows = append(rows, "("+strings.Join(fields, ", ")+")")
	}
	into := m[1]
	if m[2] != "" {
		into += " " + m[2]
	}
	return "INSERT INTO " + into + " VALUES\n  " + strings.Join(rows, ",\n  "), nil
}

// copyUnescape is the escapes COPY's text format writes.
var copyUnescape = strings.NewReplacer(
	`\\`, `\`, `\b`, "\b", `\f`, "\f", `\n`, "\n", `\r`, "\r", `\t`, "\t", `\v`, "\v",
)

// copyField is one field of a COPY text row as an SQL literal.
func copyField(f string) string {
	if f == `\N` {
		return "NULL"
	}
	return "'" + strings.ReplaceAll(copyUnescape.Replace(f), "'", "''") + "'"
}
