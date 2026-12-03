package manifests_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestThePlexUsersSwitchGrantsAndConfigures: clustarr's PlexUsers and
// PlexSharings are reconciled by default beside the collections, with the
// RBAC for them; plex.clustarr.users=false grants none and tells the manager.
func TestThePlexUsersSwitchGrantsAndConfigures(t *testing.T) {
	clustarr := []string{
		"plex.clustarr.enabled=true",
		"plex.clustarr.pathMappings[0].clustarr=/data/media", "plex.clustarr.pathMappings[0].plex=/library",
	}
	on := renderChartWith(t, clustarr...)
	assert.Contains(t, on, `resources: ["plexusers", "plexsharings"]`)
	assert.Contains(t, on, `resources: ["plexusers/status", "plexsharings/status"]`)
	assert.Contains(t, on, "        users: true")

	off := renderChartWith(t, append(clustarr, "plex.clustarr.users=false")...)
	assert.NotContains(t, off, "plexusers")
	assert.Contains(t, off, "        users: false")
}
