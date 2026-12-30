package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// BuildsSchema holds cluster-plex's own tables beside Plex's: the guide
// builds and the cloud guide's cache and budget, each made where it is first
// used.
const BuildsSchema = "clusterplex"

// Declaration is what a database must hold before cluster-plex's first
// statement, which cluster-plex otherwise makes for itself: the schemas, and
// the extensions with the schema each is installed in. It is what the
// Database resource of a declared install states
// (docs/configuration.md, "The database, declared to CloudNativePG").
type Declaration struct {
	Schemas    []string
	Extensions []DeclaredExtension
}

// DeclaredExtension is an extension and the schema its objects are in.
type DeclaredExtension struct{ Name, Schema string }

// Declared is the Declaration for Plex's tables in schema: Plex's schema
// with pg_trgm and unaccent in it, as the dump installs them; a schema of
// its own for fuzzystrmatch, whose levenshtein(text, text) has the
// signature of the wrapper Plex calls; and cluster-plex's own.
func Declared(schema string) Declaration {
	return Declaration{
		Schemas: []string{schema, FuzzySchema, BuildsSchema},
		Extensions: []DeclaredExtension{
			{Name: "pg_trgm", Schema: schema},
			{Name: "unaccent", Schema: schema},
			{Name: "fuzzystrmatch", Schema: FuzzySchema},
		},
	}
}

// missing names what of d the database conn is on does not hold. An
// extension is there wherever it is installed: a database that was prepared
// before it was declared keeps its extensions where they are.
func (d Declaration) missing(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	have := func(query string) ([]string, error) {
		rows, err := conn.Query(ctx, query)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	schemas, err := have("SELECT nspname::text FROM pg_catalog.pg_namespace")
	if err != nil {
		return nil, err
	}
	extensions, err := have("SELECT extname::text FROM pg_catalog.pg_extension")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range d.Schemas {
		if !slices.Contains(schemas, s) {
			out = append(out, "schema "+s)
		}
	}
	for _, e := range d.Extensions {
		if !slices.Contains(extensions, e.Name) {
			out = append(out, "extension "+e.Name)
		}
	}
	return out, nil
}

// waitDeclared returns once the database holds d, or an error naming what
// is missing after attempts looks. The operator makes a Database's schemas
// and extensions once its Cluster is up, which is about when the first pod
// connects: a pod that looked once would fail on an install that was a
// moment from ready.
func waitDeclared(ctx context.Context, log *slog.Logger, conn *pgx.Conn, d Declaration, attempts int, interval time.Duration) error {
	var missing []string
	for attempt := 1; attempt <= attempts; attempt++ {
		var err error
		if missing, err = d.missing(ctx, conn); err != nil {
			return fmt.Errorf("read what the database holds: %w", err)
		}
		if len(missing) == 0 {
			return nil
		}
		log.Info("waiting for CloudNativePG to make what the database is declared with", "missing", missing, "attempt", attempt, "of", attempts)
		if attempt == attempts {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
	return fmt.Errorf("the database is declared to CloudNativePG (postgres.cnpg.enabled) and still lacks %s: "+
		"cluster-plex creates none of them under that switch; they are the Database resource's to state", strings.Join(missing, ", "))
}
