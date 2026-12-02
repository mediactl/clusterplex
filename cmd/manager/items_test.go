package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/plexextras"
)

// fakeExtras stands in for plexextras.Store: it validates as the store
// does, records what it was told, and answers a fixed result.
type fakeExtras struct {
	source   string
	wrote    []plexextras.Write
	applied  []int64
	result   plexextras.Result
	applyErr error
}

func (f *fakeExtras) Write(_ context.Context, source string, w plexextras.Write) (plexextras.Result, error) {
	for _, it := range w.Items {
		if it.RatingKey == "" {
			return plexextras.Result{}, errors.Join(plexextras.ErrInvalid, errors.New("item 0 has no ratingKey"))
		}
	}
	f.source = source
	f.wrote = append(f.wrote, w)
	return f.result, nil
}

func (f *fakeExtras) ApplySection(_ context.Context, section int64) (int64, error) {
	f.applied = append(f.applied, section)
	return 2, f.applyErr
}

func (f *fakeExtras) ApplyRow(context.Context, int64, int64) (int64, error) { return 0, nil }

func itemsRequest(target, body string) *http.Request {
	return httptest.NewRequest(http.MethodPut, target, strings.NewReader(body))
}

const oneItem = `{"items":[{"ratingKey":"heat","type":"movie","guids":["plex://movie/5d77"],"rating":8.7,"audienceRating":null}],"delete":["gone"]}`

// A push is stored under the pusher's source and, having changed
// something, applied at once to the sections the projection owns: any pod
// answers, holder or not, since the state is in the shared database.
func TestItemsToldAreStoredAndAppliedAtOnce(t *testing.T) {
	m := newTestManager()
	withSections(m)
	ex := &fakeExtras{result: plexextras.Result{Source: "catalog", Previous: 4, Revision: 5, Stored: 1, Deleted: 1}}
	m.extras = ex
	rr := httptest.NewRecorder()
	m.probeHandler().ServeHTTP(rr, itemsRequest("/api/v1/items?source=catalog&replace=true", oneItem))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.JSONEq(t, `{"source":"catalog","previous":4,"revision":5,"stored":1,"unchanged":0,"deleted":1,"applied":2}`, rr.Body.String())
	require.Equal(t, "catalog", ex.source)
	require.Len(t, ex.wrote, 1)
	w := ex.wrote[0]
	require.True(t, w.Replace)
	require.Equal(t, []string{"gone"}, w.Delete)
	require.Equal(t, []plexextras.Item{{
		RatingKey: "heat", Type: "movie", GUIDs: []string{"plex://movie/5d77"},
		Rating: plexextras.Rated(8.7), AudienceRating: plexextras.NotRated(),
	}}, w.Items)
	require.Equal(t, []int64{1}, ex.applied, "the provisioned section, and no other")
}

// A push that changed nothing writes no row of Plex's, and a pusher that
// names no source writes the default one.
func TestItemsToldAgainApplyNothing(t *testing.T) {
	m := newTestManager()
	withSections(m)
	ex := &fakeExtras{result: plexextras.Result{Source: "default", Previous: 5, Revision: 5, Unchanged: 1}}
	m.extras = ex
	rr := httptest.NewRecorder()
	m.probeHandler().ServeHTTP(rr, itemsRequest("/api/v1/items", oneItem))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Equal(t, plexextras.DefaultSource, ex.source)
	require.False(t, ex.wrote[0].Replace)
	require.Empty(t, ex.applied)
}

// A write is kept even when the apply after it fails: the answer says so,
// and the watcher's pass applies it.
func TestAStoredPushSaysWhenItsApplyFailed(t *testing.T) {
	m := newTestManager()
	withSections(m)
	m.extras = &fakeExtras{result: plexextras.Result{Source: "default", Revision: 1, Stored: 1}, applyErr: errors.New("the database went away")}
	rr := httptest.NewRecorder()
	m.probeHandler().ServeHTTP(rr, itemsRequest("/api/v1/items", oneItem))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `"applyError":"the database went away"`)
}

// What the route refuses, and how: a token Plex does not accept, a body
// that is not the document, an item the store calls invalid, another
// method, and a pod with no library database.
func TestTheItemsRouteRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(m *Manager)
		request *http.Request
		code    int
		says    string
	}{
		"a token Plex does not accept": {
			func(m *Manager) { m.tokenValid = func(context.Context, string) bool { return false } },
			itemsRequest("/api/v1/items", oneItem), http.StatusUnauthorized, "X-Plex-Token",
		},
		"not the document":  {nil, itemsRequest("/api/v1/items", `[1,2`), http.StatusBadRequest, "items document"},
		"an invalid item":   {nil, itemsRequest("/api/v1/items", `{"items":[{"type":"movie"}]}`), http.StatusBadRequest, "no ratingKey"},
		"a replace of what": {nil, itemsRequest("/api/v1/items?replace=maybe", oneItem), http.StatusBadRequest, "replace"},
		"a GET":             {nil, httptest.NewRequest(http.MethodGet, "/api/v1/items", nil), http.StatusMethodNotAllowed, "PUT"},
		"no database":       {func(m *Manager) { m.extras = nil }, itemsRequest("/api/v1/items", oneItem), http.StatusServiceUnavailable, "database"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newTestManager()
			withSections(m)
			ex := &fakeExtras{}
			m.extras = ex
			if tc.prepare != nil {
				tc.prepare(m)
			}
			rr := httptest.NewRecorder()
			m.probeHandler().ServeHTTP(rr, tc.request)
			require.Equal(t, tc.code, rr.Code, rr.Body.String())
			require.Contains(t, rr.Body.String(), tc.says)
			require.Empty(t, ex.wrote, "nothing was stored")
		})
	}
}

// The server's own token is accepted without asking Plex, so a push is
// stored while Plex is not answering; any other token is Plex's to judge.
func TestTheServersOwnTokenNeedsNoAnswerFromPlex(t *testing.T) {
	m := newTestManager()
	dir := t.TempDir()
	m.Config.PlexDir = dir
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".LocalAdminToken"), []byte("the-servers-token\n"), 0o600))
	m.plexAddr = "127.0.0.1:1" // nothing answers there
	require.True(t, m.mayTellItems(t.Context(), "the-servers-token"))
	require.False(t, m.mayTellItems(t.Context(), "another-token"))
	require.False(t, m.mayTellItems(t.Context(), ""))
}
