package main

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The chart tells a Plex pod its database is declared to CloudNativePG with
// CLUSTERPLEX_POSTGRES_CNPG; the start that prepares the database has to be
// the one that hears it.
func TestADeclaredDatabaseIsPreparedAsDeclared(t *testing.T) {
	podIdentity(t)
	options := func() bool {
		c, err := loadConfig(nil)
		require.NoError(t, err)
		cfg, err := pgx.ParseConfig(c.Postgres.DSN())
		require.NoError(t, err)
		o := (&Manager{Config: c}).bootstrapOptions(cfg)
		assert.Equal(t, c.Postgres.Schema, o.Schema)
		assert.Equal(t, c.SchemaDir, o.SchemaDir)
		return o.Declared
	}
	assert.False(t, options(), "a database is the manager's to prepare unless it is told otherwise")
	t.Setenv("CLUSTERPLEX_POSTGRES_CNPG", "true")
	assert.True(t, options())
}
