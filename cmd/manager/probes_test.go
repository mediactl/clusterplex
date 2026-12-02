package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProbesReflectManagerState(t *testing.T) {
	m := &Manager{isStarting: true}
	h := m.probeHandler()
	get := func(path string) int {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr.Code
	}

	assert.Equal(t, http.StatusOK, get("/livez"))
	assert.Equal(t, http.StatusServiceUnavailable, get("/readyz"))
	assert.Equal(t, http.StatusServiceUnavailable, get("/startupz"))

	m.mu.Lock()
	m.isReady, m.isStarting = true, false
	m.mu.Unlock()

	assert.Equal(t, http.StatusOK, get("/readyz"))
	assert.Equal(t, http.StatusOK, get("/startupz"))
}

// The probe port is open to the pod network, so Go's profiles are served
// there only when asked for.
func TestTheProfilesAreServedOnlyWhenAskedFor(t *testing.T) {
	get := func(m *Manager, path string) int {
		rec := httptest.NewRecorder()
		m.probeHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}
	off := newTestManager()
	assert.Equal(t, http.StatusNotFound, get(off, "/debug/pprof/heap"))
	assert.Equal(t, http.StatusNotFound, get(off, "/debug/pprof/"))

	on := newTestManager()
	on.Config.Pprof = true
	assert.Equal(t, http.StatusOK, get(on, "/debug/pprof/heap"))
	assert.Equal(t, http.StatusOK, get(on, "/debug/pprof/allocs"))
	assert.Equal(t, http.StatusOK, get(on, "/debug/pprof/goroutine"))
	assert.Equal(t, http.StatusNotFound, get(on, "/debug/pprof/cmdline"), "the command line is not served")
	assert.Equal(t, http.StatusOK, get(on, "/metrics"), "what the port served before is still there")
}

func TestTheProfilesSwitchIsAFlagAndAnEnvironmentVariable(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig(nil)
	require.NoError(t, err)
	assert.False(t, c.Pprof, "off unless asked")

	c, err = loadConfig([]string{"--pprof"})
	require.NoError(t, err)
	assert.True(t, c.Pprof)

	t.Setenv("CLUSTERPLEX_PPROF", "true")
	c, err = loadConfig(nil)
	require.NoError(t, err)
	assert.True(t, c.Pprof)
}
