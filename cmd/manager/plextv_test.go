package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// relayed is what the fake plex.tv saw of one request.
type relayed struct {
	Method, Path, Query, Body        string
	Token, ClientID, Product, Accept string
	ContentType, Forwarded           string
}

type plexTVRig struct {
	m   *Manager
	mux *http.ServeMux
	mu  sync.Mutex
	got []relayed
}

// newPlexTVRig is a lease-holding manager whose server is claimed as
// mach1 (its ProcessedMachineIdentifier; its MachineIdentifier is a UUID
// that is not its id) with token "server-token", relaying to a fake plex.tv.
func newPlexTVRig(t *testing.T, prefs string) *plexTVRig {
	t.Helper()
	g := &plexTVRig{}
	tv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.got = append(g.got, relayed{
			Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body),
			Token: r.Header.Get("X-Plex-Token"), ClientID: r.Header.Get("X-Plex-Client-Identifier"),
			Product: r.Header.Get("X-Plex-Product"), Accept: r.Header.Get("Accept"),
			ContentType: r.Header.Get("Content-Type"), Forwarded: r.Header.Get(forwardedHeader),
		})
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `<MediaContainer size="0"/>`)
	}))
	t.Cleanup(tv.Close)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Preferences.xml"), []byte(prefs), 0o600))
	g.m = &Manager{Config: Config{PlexDir: dir}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), plexTVURL: tv.URL}
	g.m.stopLeader = func() {}
	g.mux = http.NewServeMux()
	g.m.registerPlexTV(g.mux)
	return g
}

const claimedPrefs = `<?xml version="1.0" encoding="utf-8"?>
<Preferences MachineIdentifier="0b8f6a52-uuid" ProcessedMachineIdentifier="mach1" PlexOnlineToken="server-token"/>`

func (g *plexTVRig) do(method, path, token, body string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, PlexTVPrefix+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, req)
	return rec
}

func (g *plexTVRig) seen() []relayed {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]relayed(nil), g.got...)
}

func TestTheRelayAsksPlexTVWithTheServersOwnToken(t *testing.T) {
	g := newPlexTVRig(t, claimedPrefs)
	rec := g.do(http.MethodPost, "/api/servers/mach1/shared_servers", "server-token", `{"server_id":"mach1"}`,
		"Accept", "application/xml", "Content-Type", "application/json")
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, `<MediaContainer size="0"/>`, rec.Body.String())
	assert.Equal(t, "application/xml", rec.Header().Get("Content-Type"))

	rec = g.do(http.MethodPut, "/api/v2/sharings/5?allowSync=1&filterMovies=contentRating%3DG%252CPG", "server-token", "")
	require.Equal(t, http.StatusCreated, rec.Code)

	seen := g.seen()
	require.Len(t, seen, 2)
	assert.Equal(t, relayed{
		Method: http.MethodPost, Path: "/api/servers/mach1/shared_servers", Body: `{"server_id":"mach1"}`,
		Token: "server-token", ClientID: "mach1", Product: "cluster-plex", Accept: "application/xml", ContentType: "application/json",
	}, seen[0])
	assert.Equal(t, "/api/v2/sharings/5", seen[1].Path)
	assert.Equal(t, "allowSync=1&filterMovies=contentRating%3DG%252CPG", seen[1].Query, "the query reaches plex.tv as sent")
}

func TestTheRelayRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		prefs, method, path, token string
		header                     []string
		want                       int
	}{
		"no token":                      {claimedPrefs, http.MethodGet, "/api/users", "", nil, http.StatusUnauthorized},
		"another token":                 {claimedPrefs, http.MethodGet, "/api/users", "a-friends-token", nil, http.StatusUnauthorized},
		"a forged forward":              {claimedPrefs, http.MethodGet, "/api/users", "a-friends-token", []string{forwardedHeader, "1"}, http.StatusUnauthorized},
		"another server's sharing":      {claimedPrefs, http.MethodDelete, "/api/servers/other/shared_servers/7", "server-token", nil, http.StatusForbidden},
		"the UUID, which is not the id": {claimedPrefs, http.MethodGet, "/api/servers/0b8f6a52-uuid", "server-token", nil, http.StatusForbidden},
		"an id that is no number":       {claimedPrefs, http.MethodPut, "/api/v2/sharings/me", "server-token", nil, http.StatusBadRequest},
		"a call sharing never makes":    {claimedPrefs, http.MethodDelete, "/api/users", "server-token", nil, http.StatusMethodNotAllowed},
		"a path off the list":           {claimedPrefs, http.MethodGet, "/api/v2/user/privacy", "server-token", nil, http.StatusNotFound},
		"an unclaimed server": {`<?xml version="1.0" encoding="utf-8"?><Preferences MachineIdentifier="mach1"/>`,
			http.MethodGet, "/api/users", "server-token", nil, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			g := newPlexTVRig(t, tc.prefs)
			rec := g.do(tc.method, tc.path, tc.token, "", tc.header...)
			assert.Equal(t, tc.want, rec.Code, rec.Body.String())
			assert.Empty(t, g.seen(), "nothing reached plex.tv")
		})
	}
}

func TestTheRelayKeepsAwayFromPlexTVWhenBlocked(t *testing.T) {
	g := newPlexTVRig(t, claimedPrefs)
	g.m.Config.BlockPlexTV = true
	rec := g.do(http.MethodGet, "/api/users", "server-token", "")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Empty(t, g.seen())
}

func TestAForwardedRelayToAPodWithoutTheLeaseIsAskedAgain(t *testing.T) {
	g := newPlexTVRig(t, claimedPrefs)
	g.m.stopLeader = nil
	rec := g.do(http.MethodGet, "/api/users", "server-token", "", forwardedHeader, "1")
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Empty(t, g.seen())
}
