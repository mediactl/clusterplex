package manifests_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	plexbootstrap "github.com/mediactl/clusterplex/pkg/plex/bootstrap"
)

// declaredDatabase is what the chart renders of a database declared to
// CloudNativePG: the ConfigMaps of init SQL, by name, and whether the Plex
// pods are told (CLUSTERPLEX_POSTGRES_CNPG).
func declaredDatabase(t *testing.T, set ...string) (scripts map[string]map[string]string, told bool) {
	t.Helper()
	scripts = map[string]map[string]string{}
	dec := yaml.NewDecoder(strings.NewReader(renderChartWith(t, set...)))
	for {
		var o struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Data map[string]string `yaml:"data"`
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name string `yaml:"name"`
							Env  []struct {
								Name  string `yaml:"name"`
								Value string `yaml:"value"`
							} `yaml:"env"`
						} `yaml:"containers"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		if err := dec.Decode(&o); errors.Is(err, io.EOF) {
			break
		} else {
			require.NoError(t, err)
		}
		if o.Kind == "ConfigMap" && strings.HasSuffix(o.Metadata.Name, "-postgres-init-sql") {
			scripts[o.Metadata.Name] = o.Data
		}
		for _, c := range o.Spec.Template.Spec.Containers {
			for _, e := range c.Env {
				if e.Name == "CLUSTERPLEX_POSTGRES_CNPG" {
					require.Equal(t, "StatefulSet", o.Kind)
					require.Equal(t, "true", e.Value)
					told = true
				}
			}
		}
	}
	return scripts, told
}

// TestADeclaredDatabasesInitSQLIsWhatTheManagerLoads: with
// postgres.cnpg.enabled the chart renders the library's schema for the
// Cluster that makes the database to run. It has to be the scripts this
// tree's schema files make, byte for byte: they end by writing their
// revision, which the image looks for, and a ConfigMap that held anything
// else would give a database the first pod loads over.
func TestADeclaredDatabasesInitSQLIsWhatTheManagerLoads(t *testing.T) {
	want, err := plexbootstrap.InitSQL("../../hack/plex-postgresql/schema", plexbootstrap.DumpSchema)
	require.NoError(t, err)

	scripts, told := declaredDatabase(t, "postgres.cnpg.enabled=true")
	assert.True(t, told, "the Plex pods are told the database is declared")
	require.Contains(t, scripts, "cp-postgres-init-sql")
	got := scripts["cp-postgres-init-sql"]
	assert.Len(t, got, len(want))
	for _, s := range want {
		assert.Equal(t, s.SQL, got[s.Name], s.Name)
	}
}

// TestADatabaseThatIsNotDeclaredIsAsItWas: the switch is off by default, and
// off the chart renders neither the scripts nor the setting.
func TestADatabaseThatIsNotDeclaredIsAsItWas(t *testing.T) {
	scripts, told := declaredDatabase(t)
	assert.Empty(t, scripts)
	assert.False(t, told)
}

// TestInitSQLIsOnlyRenderedForTheSchemaItMakes: the schema files name the
// schema plex themselves. A declared database with its tables elsewhere is
// still waited for and not created in, and is loaded by the first pod.
func TestInitSQLIsOnlyRenderedForTheSchemaItMakes(t *testing.T) {
	scripts, told := declaredDatabase(t, "postgres.cnpg.enabled=true", "postgres.schema=library")
	assert.Empty(t, scripts)
	assert.True(t, told)
}
