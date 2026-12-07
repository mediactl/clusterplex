package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	"github.com/mediactl/clusterplex/pkg/plexproject"
)

// fakeLibrary stands in for the holder's watcher: it records what the
// routes handed it and answers what it is given.
type fakeLibrary struct {
	applied []plexproject.Change
	planned []plexproject.Change
	path    string
	removed []string
	items   []clustarrwatch.PushedItem
	synced  []clustarrwatch.SyncedFile
	force   bool
	wanted  bool
	err     error
}

func (f *fakeLibrary) ApplyPushed(_ context.Context, id, path string, build func(string) ([]plexproject.Change, error)) (clustarrwatch.PushedFile, error) {
	if f.err != nil {
		return clustarrwatch.PushedFile{}, f.err
	}
	changes, err := build("/media" + strings.TrimPrefix(path, "/data/media"))
	if err != nil {
		return clustarrwatch.PushedFile{}, err
	}
	f.path, f.applied = path, changes
	return clustarrwatch.PushedFile{Section: "1", Applied: len(changes)}, nil
}

func (f *fakeLibrary) RemovePushed(_ context.Context, id string) (int, error) {
	f.removed = append(f.removed, id)
	return 2, f.err
}

func (f *fakeLibrary) TellItems(_ context.Context, items []clustarrwatch.PushedItem) (clustarrwatch.PushedItems, error) {
	f.items = items
	return clustarrwatch.PushedItems{RatingRows: 1, Refreshes: 1}, f.err
}

func (f *fakeLibrary) SyncPushed(_ context.Context, files []clustarrwatch.SyncedFile, force bool) (clustarrwatch.PushedSync, error) {
	f.synced, f.force = files, force
	return clustarrwatch.PushedSync{Needed: []string{"b"}, Deleted: 1, Current: 1}, f.err
}

func (f *fakeLibrary) PlanPushed(_ context.Context, id, path string, build func(string) ([]plexproject.Change, error)) (clustarrwatch.PlannedFile, error) {
	if f.err != nil {
		return clustarrwatch.PlannedFile{}, f.err
	}
	changes, err := build("/media" + strings.TrimPrefix(path, "/data/media"))
	if err != nil {
		return clustarrwatch.PlannedFile{}, err
	}
	f.planned = changes
	return clustarrwatch.PlannedFile{Section: "1", Changes: []plexproject.ChangePlan{{UID: id}}, WouldRemove: 3}, nil
}

func (f *fakeLibrary) PlanItems(_ context.Context, items []clustarrwatch.PushedItem) (clustarrwatch.PlannedItems, error) {
	f.items = items
	return clustarrwatch.PlannedItems{RatingRows: 2, Refreshes: 1, Changes: []plexproject.RatingChange{}}, f.err
}

func (f *fakeLibrary) PlanSync(_ context.Context, files []clustarrwatch.SyncedFile, force bool) (clustarrwatch.PlannedSync, error) {
	f.synced, f.force = files, force
	return clustarrwatch.PlannedSync{Needed: []string{"b"}, Deleted: 2, Current: 1, DryRun: true, WouldDelete: []string{"x", "y"}}, f.err
}

func (f *fakeLibrary) SyncWanted() bool { return f.wanted }

// pushedManager is a manager whose library is pushed, with lib answering
// the routes as the holder's watcher would.
func pushedManager(lib *fakeLibrary) *Manager {
	m := newTestManager()
	m.Config.Clustarr.Source = sourcePush
	m.tokenValid = func(context.Context, string) bool { return true }
	if lib != nil {
		m.pushed = lib
	}
	return m
}

func call(m *Manager, method, target, body string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	m.probeHandler().ServeHTTP(rr, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rr
}

const fileDoc = `{"version":"v7","path":"/data/media/tv/Show/S01E01-E02.mkv","sizeBytes":42,"probeHash":"ph",
	"mediaInfo":{"container":"mkv","videoCodec":"hevc","runtimeMillis":60000,"audio":[{"index":1,"codec":"eac3","language":"jpn","channels":6}]},
	"items":[
	 {"originalLanguage":"ja","chain":[
	   {"type":"show","id":"s1","guid":"plex://show/5d9c","priorGuid":"x://show/s1","title":"The Show","year":2010,"labels":["anime"]},
	   {"type":"season","id":"s1-s01","guid":"x://season/s1-s01","title":"Season 1","index":1},
	   {"type":"episode","id":"e1","guid":"x://episode/e1","title":"Pilot","index":1}]},
	 {"key":"s01e02","originalLanguage":"ja","chain":[
	   {"type":"show","id":"s1","guid":"plex://show/5d9c","priorGuid":"x://show/s1","title":"The Show","year":2010,"labels":["anime"]},
	   {"type":"season","id":"s1-s01","guid":"x://season/s1-s01","title":"Season 1","index":1},
	   {"type":"episode","id":"e2","guid":"x://episode/e2","title":"Second","index":2}]}]}`

// A posted file reaches the projection as the changes the watcher used to
// build from clustarr's resources: one per item it is on, stamped with the
// file's id, at the path Plex sees, the tracks and the chain as posted.
func TestAPostedFileReachesTheProjection(t *testing.T) {
	lib := &fakeLibrary{wanted: true}
	rr := call(pushedManager(lib), http.MethodPut, "/api/v1/library/files/9d1e-f1", fileDoc)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.JSONEq(t, `{"section":"1","applied":2,"removed":0,"syncWanted":true}`, rr.Body.String())
	require.Equal(t, "/data/media/tv/Show/S01E01-E02.mkv", lib.path, "the pusher's path, for the watcher to map")
	require.Len(t, lib.applied, 2)
	first, second := lib.applied[0], lib.applied[1]
	require.Equal(t, "9d1e-f1", first.UID)
	require.Equal(t, "9d1e-f1#s01e02", second.UID)
	require.Equal(t, "v7", first.SeedKey)
	require.Equal(t, "/media/tv/Show/S01E01-E02.mkv", first.PlexPath)
	require.Equal(t, "ph", first.Input.ProbeHash)
	require.Equal(t, "eac3", first.Input.Probe.Audio[0].Codec)
	require.Equal(t, "ja", first.Input.OriginalLanguage)
	require.Equal(t, plexproject.Node{
		Type: plexproject.TypeShow, UID: "s1", GUID: "plex://show/5d9c", PriorGUID: "x://show/s1",
		Title: "The Show", TitleSort: "show", Year: 2010, Labels: []string{"anime"},
	}, first.Item.Chain[0])
	require.Equal(t, "e2", second.Item.Chain[2].UID)
}

// A deleted file, told items and a sync each reach the watcher as posted,
// and every answer says whether the pusher is asked for a sync.
func TestTheOtherLibraryRoutes(t *testing.T) {
	lib := &fakeLibrary{}
	m := pushedManager(lib)

	rr := call(m, http.MethodDelete, "/api/v1/library/files/9d1e-f1", "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.JSONEq(t, `{"removed":2,"syncWanted":false}`, rr.Body.String())
	require.Equal(t, []string{"9d1e-f1"}, lib.removed)

	rr = call(m, http.MethodPut, "/api/v1/library/items", `{"items":[
		{"type":"movie","guids":["plex://movie/5d77","x://movie/m1"],"rating":8.7,"audienceRating":null,"refresh":true},
		{"type":"episode","guids":["x://episode/e1"],"refresh":true}]}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.JSONEq(t, `{"ratingRows":1,"refreshes":1,"syncWanted":false}`, rr.Body.String())
	require.Equal(t, []clustarrwatch.PushedItem{
		{GUIDs: []string{"plex://movie/5d77", "x://movie/m1"}, Rating: plexproject.Rating{Critic: 87}, Rated: true, Refresh: true},
		{GUIDs: []string{"x://episode/e1"}, Refresh: true},
	}, lib.items)

	rr = call(m, http.MethodPost, "/api/v1/library/sync?force=true", `{"files":[{"id":"a","version":"v1"},{"id":"b","version":"v2","keys":["s01e02"]},{"id":"held"}]}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.JSONEq(t, `{"needed":["b"],"deleted":1,"current":1,"syncWanted":false}`, rr.Body.String())
	require.True(t, lib.force)
	require.Equal(t, []clustarrwatch.SyncedFile{
		{ID: "a", Version: "v1", UIDs: []string{"a"}},
		{ID: "b", Version: "v2", UIDs: []string{"b", "b#s01e02"}},
		{ID: "held", UIDs: []string{"held"}},
	}, lib.synced)
}

// What the routes refuse, and how.
func TestTheLibraryRoutesRefuse(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare        func(m *Manager, lib *fakeLibrary)
		method, target string
		body           string
		code           int
		says           string
	}{
		"a deployment that watches clustarr": {
			func(m *Manager, _ *fakeLibrary) { m.Config.Clustarr.Source = "" },
			http.MethodPut, "/api/v1/library/files/f1", fileDoc, http.StatusConflict, "plex.clustarr.source",
		},
		"a token Plex does not accept": {
			func(m *Manager, _ *fakeLibrary) { m.tokenValid = func(context.Context, string) bool { return false } },
			http.MethodPut, "/api/v1/library/files/f1", fileDoc, http.StatusUnauthorized, "X-Plex-Token",
		},
		"a document that is not one":           {nil, http.MethodPut, "/api/v1/library/files/f1", `{"version":`, http.StatusBadRequest, "invalid"},
		"a file on no item":                    {nil, http.MethodPut, "/api/v1/library/files/f1", `{"version":"v","path":"/p"}`, http.StatusBadRequest, "on no item"},
		"an id the projection cannot look for": {nil, http.MethodDelete, "/api/v1/library/files/a_b", "", http.StatusBadRequest, "not a file id"},
		"a path no library covers": {
			func(_ *Manager, lib *fakeLibrary) { lib.err = clustarrwatch.ErrNoLibrary },
			http.MethodPut, "/api/v1/library/files/f1", fileDoc, http.StatusUnprocessableEntity, "no provisioned library",
		},
		"a sync that would empty the library": {
			func(_ *Manager, lib *fakeLibrary) { lib.err = clustarrwatch.ErrSyncRefused },
			http.MethodPost, "/api/v1/library/sync", `{"files":[]}`, http.StatusConflict, "refused",
		},
		"a projection that is not running yet": {
			func(_ *Manager, lib *fakeLibrary) { lib.err = clustarrwatch.ErrNotRunning },
			http.MethodPut, "/api/v1/library/items", `{"items":[]}`, http.StatusServiceUnavailable, "not running",
		},
		"an episode's rating": {nil, http.MethodPut, "/api/v1/library/items", `{"items":[{"type":"episode","guids":["x://e/1"],"rating":5}]}`, http.StatusBadRequest, "no sortable"},
		"a GET":               {nil, http.MethodGet, "/api/v1/library/items", "", http.StatusMethodNotAllowed, ""},
	} {
		t.Run(name, func(t *testing.T) {
			lib := &fakeLibrary{}
			m := pushedManager(lib)
			if tc.prepare != nil {
				tc.prepare(m, lib)
			}
			rr := call(m, tc.method, tc.target, tc.body)
			require.Equal(t, tc.code, rr.Code, rr.Body.String())
			require.Contains(t, rr.Body.String(), tc.says)
			require.Empty(t, lib.applied)
		})
	}
}

// A pod that does not hold the lease has no watcher: it checks the token
// and sends the request, body and all, to the pod that does; a forwarded
// request that lands on another non-holder is not forwarded again.
func TestANonHolderForwardsTheLibraryToTheLeaseHolder(t *testing.T) {
	var got, body, forwarded string
	holder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body, forwarded = r.Method+" "+r.URL.RequestURI(), string(b), r.Header.Get(forwardedHeader)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"needed":[],"deleted":0,"current":2,"syncWanted":false}`))
	}))
	defer holder.Close()
	host, port, _ := strings.Cut(strings.TrimPrefix(holder.URL, "http://"), ":")

	m := pushedManager(nil)
	m.Config.ProbePort = atoiT(t, port)
	m.Config.LeaseName = "cluster-plex-plextv"
	identity := "plex-1"
	_, err := m.K8sClient.CoordinationV1().Leases(m.Config.Namespace).Create(t.Context(), &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: m.Config.LeaseName, Namespace: m.Config.Namespace},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: &identity, LeaseDurationSeconds: new(int32(3600)), RenewTime: &metav1.MicroTime{Time: metav1.Now().Time}},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = m.K8sClient.CoreV1().Pods(m.Config.Namespace).Create(t.Context(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: identity, Namespace: m.Config.Namespace},
		Status:     corev1.PodStatus{PodIP: host},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	rr := call(m, http.MethodPost, "/api/v1/library/sync?force=true", `{"files":[{"id":"a","version":"v1"}]}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Equal(t, "POST /api/v1/library/sync?force=true", got)
	require.JSONEq(t, `{"files":[{"id":"a","version":"v1"}]}`, body)
	require.Equal(t, "1", forwarded)
	var out map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &out))
	require.EqualValues(t, 2, out["current"])

	r := httptest.NewRequest(http.MethodPost, "/api/v1/library/sync", strings.NewReader(`{"files":[]}`))
	r.Header.Set(forwardedHeader, "1")
	rr = httptest.NewRecorder()
	m.probeHandler().ServeHTTP(rr, r)
	require.Equal(t, http.StatusConflict, rr.Code, "the lease moved meanwhile: not forwarded again")
}

// A dry run is answered under watch, where the same request without it is
// refused: the plan, the counts and the list come back with "dryRun":true,
// and nothing is applied, told, removed or synced.
func TestADryRunIsAnsweredUnderWatchAndTheRealCallIsStillRefused(t *testing.T) {
	lib := &fakeLibrary{wanted: true}
	m := pushedManager(lib)
	m.Config.Clustarr.Source = "" // watch, as talos runs

	for _, tc := range []struct{ method, target, body string }{
		{http.MethodPut, "/api/v1/library/files/f1", fileDoc},
		{http.MethodPut, "/api/v1/library/items", `{"items":[{"type":"movie","guids":["plex://movie/1"],"rating":8.7}]}`},
		{http.MethodPost, "/api/v1/library/sync", `{"files":[{"id":"a","version":"v1"}]}`},
	} {
		rr := call(m, tc.method, tc.target, tc.body)
		require.Equal(t, http.StatusConflict, rr.Code, tc.target+" without dryRun")
		rr = call(m, tc.method, tc.target+"?dryRun=false", tc.body)
		require.Equal(t, http.StatusConflict, rr.Code, tc.target+" with dryRun=false")
	}
	require.Empty(t, lib.applied)
	require.Nil(t, lib.synced)
	require.Nil(t, lib.items)

	rr := call(m, http.MethodPut, "/api/v1/library/files/f1?dryRun=true", fileDoc)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.JSONEq(t, `{"dryRun":true,"syncWanted":true,"plan":{"section":"1","wouldRemove":3,"changes":[
		{"uid":"f1","current":false,"item":{"state":"","chain":null},"media":{"state":""},"streams":{"state":""},
		 "stamp":{"changes":false,"seedKeyTo":"","itemKeyTo":""},"refresh":false,"refreshItems":0,
		 "retiresMedia":false,"trashesItems":0,"removesSuperseded":0}]}}`, rr.Body.String())
	require.NotEmpty(t, lib.planned, "the document was converted as a real PUT converts it")
	require.Empty(t, lib.applied)

	rr = call(m, http.MethodPut, "/api/v1/library/items?dryRun=true", `{"items":[{"type":"movie","guids":["plex://movie/1"],"rating":8.7}]}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.JSONEq(t, `{"dryRun":true,"syncWanted":true,"ratingRows":2,"refreshes":1,"changes":[]}`, rr.Body.String())

	rr = call(m, http.MethodPost, "/api/v1/library/sync?dryRun=true&force=true", `{"files":[{"id":"a","version":"v1"}]}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.JSONEq(t, `{"dryRun":true,"syncWanted":true,"needed":["b"],"deleted":2,"current":1,"wouldDelete":["x","y"]}`, rr.Body.String())
	require.True(t, lib.force)

	// The same checks: an invalid document is a 400, a bad flag too, and a
	// route with no dry run says so.
	require.Equal(t, http.StatusBadRequest, call(m, http.MethodPut, "/api/v1/library/files/f1?dryRun=true", `{"version":"v","path":"/p"}`).Code)
	require.Equal(t, http.StatusBadRequest, call(m, http.MethodPut, "/api/v1/library/items?dryRun=maybe", `{"items":[]}`).Code)
	require.Equal(t, http.StatusBadRequest, call(m, http.MethodDelete, "/api/v1/library/files/f1?dryRun=true", "").Code)
	lib.err = clustarrwatch.ErrSyncRefused
	require.Equal(t, http.StatusConflict, call(m, http.MethodPost, "/api/v1/library/sync?dryRun=true", `{"files":[]}`).Code, "refused as a sync is")

	m.tokenValid = func(context.Context, string) bool { return false }
	require.Equal(t, http.StatusUnauthorized, call(m, http.MethodPut, "/api/v1/library/files/f1?dryRun=true", fileDoc).Code, "the same auth")
}
