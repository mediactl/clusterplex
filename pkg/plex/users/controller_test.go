package users_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/mediactl/clusterplex/pkg/plex/users"
)

const ns = "clustarr-system"

var now = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

type harness struct {
	pms    *fakePMS
	tv     *fakeTV
	dyn    *dynamicfake.FakeDynamicClient
	disc   *lockedDiscovery
	ctrl   *users.Controller
	mu     sync.Mutex
	events []string
}

// lockedDiscovery answers the discovery call the controller makes, safely
// while a test installs the CRDs.
type lockedDiscovery struct {
	discovery.DiscoveryInterface
	mu        sync.Mutex
	installed bool
}

func (d *lockedDiscovery) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.installed || gv != "catalog.clustarr.io/v1alpha1" {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: gv}, "")
	}
	return &metav1.APIResourceList{GroupVersion: gv, APIResources: []metav1.APIResource{
		{Name: "plexusers", Namespaced: true, Kind: "PlexUser"},
		{Name: "plexsharings", Namespaced: true, Kind: "PlexSharing"},
	}}, nil
}

func newHarness(t *testing.T, objs ...runtime.Object) *harness {
	t.Helper()
	h := &harness{pms: newFakePMS(t), tv: newFakeTV(t), disc: &lockedDiscovery{DiscoveryInterface: k8sfake.NewSimpleClientset().Discovery(), installed: true}}
	h.dyn = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		users.UserGVR: "PlexUserList", users.SharingGVR: "PlexSharingList",
	}, objs...)
	applyAsMergePatch(h.dyn)
	h.ctrl = &users.Controller{
		Dynamic: h.dyn, Discovery: h.disc, Namespace: ns,
		Syncer: &users.Syncer{
			PMS: users.PMS{API: h.pms.client()},
			TV:  &users.Client{BaseURL: h.tv.srv.URL, Token: func() string { return tvToken }, ClientID: clientID, HTTP: http.DefaultClient},
			Now: func() time.Time { return now },
		},
		Record: func(obj *unstructured.Unstructured, warning bool, reason, msg string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.events = append(h.events, obj.GetName()+" "+reason)
		},
		Every: 50 * time.Millisecond, Retry: 20 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return h
}

// applyAsMergePatch makes the dynamic fake take a server-side apply as a
// JSON merge patch of the stored object (collections' tests do the same):
// the apiserver's field ownership is outside these tests.
func applyAsMergePatch(dyn *dynamicfake.FakeDynamicClient) {
	dyn.PrependReactor("patch", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
		pa, ok := a.(clienttesting.PatchActionImpl)
		if !ok || pa.GetPatchType() != types.ApplyPatchType {
			return false, nil, nil
		}
		cur, err := dyn.Tracker().Get(pa.GetResource(), pa.GetNamespace(), pa.GetName())
		if err != nil {
			return true, nil, err
		}
		raw, err := json.Marshal(cur)
		if err != nil {
			return true, nil, err
		}
		merged, err := jsonpatch.MergePatch(raw, pa.GetPatch())
		if err != nil {
			return true, nil, err
		}
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(merged); err != nil {
			return true, nil, err
		}
		return true, u, dyn.Tracker().Update(pa.GetResource(), u, pa.GetNamespace())
	})
}

func (h *harness) pass(t *testing.T) {
	t.Helper()
	require.NoError(t, h.ctrl.PassOnce(t.Context()))
}

func (h *harness) user(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := h.dyn.Resource(users.UserGVR).Namespace(ns).Get(t.Context(), name, metav1.GetOptions{})
	require.NoError(t, err)
	return u
}

func (h *harness) status(t *testing.T, name string) users.UserStatus {
	t.Helper()
	return users.StatusOf[users.UserStatus](h.user(t, name))
}

func (h *harness) sharing(t *testing.T, name string) users.SharingStatus {
	t.Helper()
	u, err := h.dyn.Resource(users.SharingGVR).Namespace(ns).Get(t.Context(), name, metav1.GetOptions{})
	require.NoError(t, err)
	return users.StatusOf[users.SharingStatus](u)
}

// edit changes a PlexUser as a person would: a spec edit bumps the
// generation.
func (h *harness) edit(t *testing.T, name string, f func(u *unstructured.Unstructured)) {
	t.Helper()
	u := h.user(t, name)
	f(u)
	u.SetGeneration(u.GetGeneration() + 1)
	require.NoError(t, h.dyn.Tracker().Update(users.UserGVR, u, ns))
}

func cond(st []metav1.Condition) metav1.Condition {
	for _, c := range st {
		if c.Type == "Synced" {
			return c
		}
	}
	return metav1.Condition{}
}

func plexUser(name string, spec map[string]any, mods ...func(*unstructured.Unstructured)) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "PlexUser",
		"metadata": map[string]any{
			"name": name, "namespace": ns, "generation": int64(1), "uid": "uid-" + name,
			"creationTimestamp": now.Add(-time.Hour).Format(time.RFC3339),
		},
		"spec": spec,
	}}
	for _, m := range mods {
		m(u)
	}
	return u
}

func withFinalizer(u *unstructured.Unstructured) { u.SetFinalizers([]string{users.Finalizer}) }

func withStatus(status map[string]any) func(*unstructured.Unstructured) {
	return func(u *unstructured.Unstructured) { u.Object["status"] = status }
}

func deleting(u *unstructured.Unstructured) {
	ts := metav1.NewTime(now)
	u.SetDeletionTimestamp(&ts)
}

func plexSharing(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "PlexSharing",
		"metadata": map[string]any{"name": name, "namespace": ns, "generation": int64(1), "uid": "uid-" + name},
		"spec":     map[string]any{},
	}}
}

func aliceSpec(share map[string]any) map[string]any {
	return map[string]any{"account": "Alice@Example.com", "share": share}
}

// aliceFriend is alice as plex.tv lists her, with a share of this server.
func aliceFriend(share tvShare) tvUser {
	return tvUser{ID: 5, Username: "alice", Email: "alice@example.com", Title: "alice", Shares: []tvShare{share}}
}

func TestAnInviteIsSentOncePerGeneration(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{
		"allowDownloads": true,
		"restrictions":   map[string]any{"movies": map[string]any{"allowRatings": []any{"G", "PG"}}},
	})))

	h.pass(t)
	w := h.tv.writes()
	require.Len(t, w, 1)
	assert.Equal(t, "POST /api/servers/mach1/shared_servers", w[0].Method+" "+w[0].Path)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(w[0].Body), &body))
	assert.Equal(t, map[string]any{
		"server_id": machine,
		"shared_server": map[string]any{
			// An empty list shares every library, each named explicitly.
			"library_section_ids": []any{float64(10), float64(11), float64(12)},
			"invited_email":       "Alice@Example.com",
		},
		"sharing_settings": map[string]any{
			"allowSync": "1", "allowCameraUpload": "0", "allowChannels": "0",
			"filterMovies": "contentRating=G%2CPG", "filterTelevision": "", "filterMusic": "",
		},
	}, body)
	st := h.status(t, "alice")
	assert.Equal(t, users.StateInvited, st.State)
	assert.Equal(t, int64(1), st.InvitedGeneration)
	require.NotNil(t, st.InvitedAt)
	assert.Equal(t, "True", string(cond(st.Conditions).Status))
	assert.Contains(t, h.user(t, "alice").GetFinalizers(), users.Finalizer)

	// The invite is declined: plex.tv lists no invite and no share. It is
	// not sent again, pass after pass.
	for range 3 {
		h.pass(t)
	}
	assert.Len(t, h.tv.writes(), 1, "no second invite for the same generation")
	st = h.status(t, "alice")
	assert.Equal(t, users.StateDeclined, st.State)
	assert.Equal(t, users.ReasonDeclined, cond(st.Conditions).Reason)
	assert.Equal(t, "False", string(cond(st.Conditions).Status))

	// A spec edit is a new generation and sends a new invite.
	h.edit(t, "alice", func(u *unstructured.Unstructured) {
		require.NoError(t, unstructured.SetNestedField(u.Object, true, "spec", "share", "allowLiveTV"))
	})
	h.pass(t)
	assert.Len(t, h.tv.writes(), 2)
	st = h.status(t, "alice")
	assert.Equal(t, users.StateInvited, st.State)
	assert.Equal(t, int64(2), st.InvitedGeneration)
	assert.Equal(t, int64(2), st.ObservedGeneration)
}

func TestAPendingInviteIsInvitedAndNotEdited(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{"allowDownloads": true})))
	h.tv.invites = []tvInvite{{ID: 31, Email: "alice@example.com", Server: srvName, Friend: true, Srv: true}}
	h.pass(t)
	assert.Empty(t, h.tv.writes())
	st := h.status(t, "alice")
	assert.Equal(t, users.StateInvited, st.State)
	assert.Equal(t, int64(1), st.InvitedGeneration, "an invite found is this generation's")
}

func TestAFriendWithoutThisServersShareIsInvitedByID(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{"libraries": []any{"movies"}})))
	h.tv.users = []tvUser{aliceFriend(tvShare{ID: 70, Machine: "another"})}
	h.pass(t)
	w := h.tv.writes()
	require.Len(t, w, 1)
	var body struct {
		Shared map[string]any `json:"shared_server"`
	}
	require.NoError(t, json.Unmarshal([]byte(w[0].Body), &body))
	assert.Equal(t, map[string]any{"library_section_ids": []any{float64(10)}, "invited_id": float64(5)}, body.Shared)
}

func TestAnActiveShareIsBroughtToTheSpec(t *testing.T) {
	spec := aliceSpec(map[string]any{
		"libraries":      []any{"Movies", "tv"},
		"allowDownloads": true,
		"allowLiveTV":    true,
		"restrictions": map[string]any{
			"movies":     map[string]any{"allowRatings": []any{"PG", "G"}, "excludeLabels": []any{"private"}},
			"television": map[string]any{"excludeRatings": []any{"TV-MA"}},
		},
	})
	h := newHarness(t, plexUser("alice", spec))
	u := aliceFriend(tvShare{ID: 77, Machine: machine, LastSeen: 1764676800})
	u.Sync, u.Movies = false, "contentRating=G"
	h.tv.users = []tvUser{u}
	h.tv.held[77] = []int{10} // movies only

	h.pass(t)

	w := h.tv.writes()
	require.Len(t, w, 2, "exactly the sections and the settings")
	assert.Equal(t, "PUT /api/servers/mach1/shared_servers/77", w[0].Method+" "+w[0].Path)
	assert.JSONEq(t, `{"server_id":"mach1","shared_server":{"library_section_ids":[10,11]}}`, w[0].Body)
	assert.Equal(t, "PUT /api/v2/sharings/5", w[1].Method+" "+w[1].Path)
	assert.Equal(t, "1", w[1].Query.Get("allowSync"))
	assert.Equal(t, "0", w[1].Query.Get("allowCameraUpload"))
	assert.Equal(t, "1", w[1].Query.Get("allowChannels"))
	assert.Equal(t, "contentRating=PG%2CG|label!=private", w[1].Query.Get("filterMovies"))
	assert.Equal(t, "contentRating!=TV-MA", w[1].Query.Get("filterTelevision"))
	assert.Equal(t, "", w[1].Query.Get("filterMusic"))
	assert.Equal(t, 1, h.tv.count("GET", "/api/users"), "one users list a pass")
	assert.Equal(t, 1, h.tv.count("GET", "/api/invites/requested"))

	st := h.status(t, "alice")
	assert.Equal(t, users.StateActive, st.State)
	assert.Equal(t, int64(5), st.ID)
	assert.Equal(t, "alice", st.Username)
	require.NotNil(t, st.LastSeenAt)
	assert.Equal(t, int64(1764676800), st.LastSeenAt.Unix())
	assert.Equal(t, "True", string(cond(st.Conditions).Status))
	assert.Equal(t, users.ReasonSynced, cond(st.Conditions).Reason)
	require.NotNil(t, st.Observed)
	assert.Equal(t, []string{"Movies", "TV"}, st.Observed.Libraries)
	assert.True(t, st.Observed.AllowDownloads && st.Observed.AllowLiveTV)
	assert.False(t, st.Observed.AllowCameraUpload)
	require.NotNil(t, st.Observed.Restrictions)
	assert.Equal(t, []string{"G", "PG"}, sorted(st.Observed.Restrictions.Movies.AllowRatings))
	// The ratings the user sees: the catalog's that pass the filter for the
	// library's type.
	assert.Equal(t, []users.UserLibrary{
		{Title: "Movies", Type: "movie", Ratings: []string{"G", "PG"}},
		{Title: "TV", Type: "show", Ratings: []string{"TV-14", "TV-Y"}},
	}, st.Libraries)

	// Plex now holds the spec: the next pass writes nothing.
	h.tv.reset()
	h.tv.held[77] = []int{10, 11}
	u.Sync, u.Camera, u.Channels = true, false, true
	u.Movies, u.Television = "label!=private|contentRating=G%2CPG", "contentRating!=TV-MA"
	h.tv.users = []tvUser{u}
	h.pass(t)
	assert.Empty(t, h.tv.writes())
	assert.Equal(t, users.StateActive, h.status(t, "alice").State)
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

func TestAnExpiredUserLosesTheShareOrTheInvite(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(h *harness)
		want  string
	}{
		"an accepted share is removed": {
			setup: func(h *harness) { h.tv.users = []tvUser{aliceFriend(tvShare{ID: 77, Machine: machine})} },
			want:  "DELETE /api/servers/mach1/shared_servers/77",
		},
		"a pending invite is cancelled": {
			setup: func(h *harness) {
				h.tv.invites = []tvInvite{{ID: 31, Email: "alice@example.com", Server: srvName, Friend: true, Srv: true}}
			},
			want: "DELETE /api/invites/requested/31",
		},
	} {
		t.Run(name, func(t *testing.T) {
			spec := aliceSpec(map[string]any{})
			spec["expires"] = now.Add(-time.Minute).Format(time.RFC3339)
			h := newHarness(t, plexUser("alice", spec))
			tc.setup(h)
			h.pass(t)
			w := h.tv.writes()
			require.Len(t, w, 1)
			assert.Equal(t, tc.want, w[0].Method+" "+w[0].Path)
			if w[0].Path == "/api/invites/requested/31" {
				assert.Equal(t, "1", w[0].Query.Get("friend"))
				assert.Equal(t, "1", w[0].Query.Get("server"))
				assert.Equal(t, "0", w[0].Query.Get("home"))
			}
			st := h.status(t, "alice")
			assert.Equal(t, users.StateExpired, st.State)
			assert.Equal(t, "True", string(cond(st.Conditions).Status))
			assert.Equal(t, users.ReasonExpired, cond(st.Conditions).Reason)
			assert.Empty(t, st.Libraries)

			h.tv.reset()
			h.pass(t)
			assert.Empty(t, h.tv.writes(), "nothing left to remove")
			assert.Equal(t, users.StateExpired, h.status(t, "alice").State)
		})
	}
}

func TestAFutureExpiryChangesNothing(t *testing.T) {
	spec := aliceSpec(map[string]any{})
	spec["expires"] = now.Add(time.Hour).Format(time.RFC3339)
	h := newHarness(t, plexUser("alice", spec))
	h.tv.users = []tvUser{aliceFriend(tvShare{ID: 77, Machine: machine})}
	h.tv.held[77] = []int{10, 11, 12}
	h.pass(t)
	assert.Empty(t, h.tv.writes())
	assert.Equal(t, users.StateActive, h.status(t, "alice").State)
}

func TestDeletionRemovesTheShareThenReleasesTheFinalizer(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{}), withFinalizer, deleting))
	h.tv.users = []tvUser{aliceFriend(tvShare{ID: 77, Machine: machine})}

	h.tv.setFail("GET /api/users", http.StatusServiceUnavailable)
	h.pass(t)
	assert.Contains(t, h.user(t, "alice").GetFinalizers(), users.Finalizer, "plex.tv is down: the finalizer holds")
	assert.Empty(t, h.tv.writes())

	h.tv.setFail("GET /api/users", 0)
	h.pass(t)
	w := h.tv.writes()
	require.Len(t, w, 1)
	assert.Equal(t, "DELETE /api/servers/mach1/shared_servers/77", w[0].Method+" "+w[0].Path)
	assert.Empty(t, h.user(t, "alice").GetFinalizers())
}

func TestDeletionOfAShareAlreadyGoneIsDone(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{}), withFinalizer, deleting))
	h.tv.users = []tvUser{aliceFriend(tvShare{ID: 77, Machine: machine})}
	h.tv.setFail("DELETE /api/servers/mach1/shared_servers/77", http.StatusNotFound)
	h.pass(t)
	assert.Empty(t, h.user(t, "alice").GetFinalizers(), "a 404 counts as removed")
}

func TestDeletionOfAnInviteOnlyUserCancelsTheInvite(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{}), withFinalizer, deleting))
	h.tv.invites = []tvInvite{{ID: 31, Email: "alice@example.com", Server: srvName, Srv: true}}
	h.pass(t)
	w := h.tv.writes()
	require.Len(t, w, 1)
	assert.Equal(t, "DELETE /api/invites/requested/31", w[0].Method+" "+w[0].Path)
	assert.Empty(t, h.user(t, "alice").GetFinalizers())
}

func TestAnUnknownLibrarySendsNothing(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{"libraries": []any{"Movies", "Anime"}})))
	h.pass(t)
	assert.Empty(t, h.tv.writes())
	st := h.status(t, "alice")
	c := cond(st.Conditions)
	assert.Equal(t, users.ReasonLibraryNotFound, c.Reason)
	assert.Equal(t, "False", string(c.Status))
	assert.Contains(t, c.Message, `"Anime"`)

	// The same with an accepted share: it is not touched.
	h.tv.users = []tvUser{aliceFriend(tvShare{ID: 77, Machine: machine})}
	h.pass(t)
	assert.Empty(t, h.tv.writes())
}

func TestAHomeUserIsRefusedAndNeverTouched(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{"allowDownloads": true})))
	u := aliceFriend(tvShare{ID: 77, Machine: machine})
	u.Home = true
	h.tv.users = []tvUser{u}
	h.pass(t)
	assert.Empty(t, h.tv.writes())
	st := h.status(t, "alice")
	assert.Equal(t, users.StateFailed, st.State)
	assert.True(t, st.Home)
	assert.Equal(t, users.ReasonRefused, cond(st.Conditions).Reason)
	assert.Contains(t, cond(st.Conditions).Message, "Home")
}

func TestARefusedInviteIsNotAskedAgainUntilTheSpecChanges(t *testing.T) {
	h := newHarness(t, plexUser("nobody@example.com", map[string]any{"account": "nobody@example.com"}))
	h.tv.setFail("POST /api/servers/mach1/shared_servers", http.StatusUnprocessableEntity)
	h.pass(t)
	h.pass(t)
	assert.Len(t, h.tv.writes(), 1)
	st := h.status(t, "nobody@example.com")
	assert.Equal(t, users.StateFailed, st.State)
	assert.Equal(t, users.ReasonRefused, cond(st.Conditions).Reason)
	assert.Contains(t, cond(st.Conditions).Message, "422")
}

func TestPlexTVBeingDownKeepsWhatTheLastSyncRecorded(t *testing.T) {
	prev := map[string]any{
		"observedGeneration": int64(1), "state": "Active", "id": int64(5), "username": "alice",
		"libraries":    []any{map[string]any{"title": "Movies", "type": "movie", "ratings": []any{"G"}}},
		"lastSyncedAt": "2026-12-02T11:00:00Z",
	}
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{}), withStatus(prev)), plexSharing("plex"))
	h.tv.setFail("GET /api/users", http.StatusBadGateway)
	h.pass(t)
	assert.Empty(t, h.tv.writes())
	st := h.status(t, "alice")
	assert.Equal(t, users.StateActive, st.State)
	assert.Equal(t, []users.UserLibrary{{Title: "Movies", Type: "movie", Ratings: []string{"G"}}}, st.Libraries)
	assert.Equal(t, "2026-12-02T11:00:00Z", st.LastSyncedAt.UTC().Format(time.RFC3339))
	assert.Equal(t, users.ReasonPlexUnavailable, cond(st.Conditions).Reason)
	assert.Equal(t, "False", string(cond(st.Conditions).Status))
	sh := h.sharing(t, "plex")
	assert.Equal(t, users.ReasonPlexUnavailable, cond(sh.Conditions).Reason)
}

func TestPlexBeingDownIsPlexUnavailableToo(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{})))
	h.pms.down = true
	h.pass(t)
	assert.Empty(t, h.tv.writes())
	assert.Equal(t, users.ReasonPlexUnavailable, cond(h.status(t, "alice").Conditions).Reason)
}

func TestSharingListsTheCatalogAndWhatNoPlexUserDeclares(t *testing.T) {
	h := newHarness(t,
		plexUser("alice", aliceSpec(map[string]any{})),
		plexSharing("plex"),
	)
	h.tv.owner = "theowner"
	alice := aliceFriend(tvShare{ID: 77, Machine: machine})
	h.tv.held[77] = []int{10, 11, 12}
	bob := tvUser{
		ID: 6, Username: "bob", Email: "bob@example.com", Title: "bob", Sync: true, Television: "contentRating=TV-Y",
		Shares: []tvShare{{ID: 88, Machine: machine}},
	}
	h.tv.held[88] = []int{11}
	carol := tvUser{ID: 7, Username: "carol", Title: "carol", Shares: []tvShare{{ID: 99, Machine: "another"}}}
	dan := tvUser{ID: 8, Username: "dan", Title: "dan", Shares: []tvShare{{ID: 100, Machine: machine, Pending: true}}}
	h.tv.users = []tvUser{alice, bob, carol, dan}
	h.tv.invites = []tvInvite{
		{ID: 31, Email: "eve@example.com", Username: "eve", Server: srvName, Friend: true, Srv: true},
		{ID: 32, Email: "frank@example.com", Server: "somebody else's server", Friend: true, Srv: true},
		{ID: 33, Email: "alice@example.com", Server: srvName, Friend: true, Srv: true},
	}

	h.pass(t)

	sh := h.sharing(t, "plex")
	assert.Equal(t, &users.ServerIdentity{Name: srvName, MachineIdentifier: machine}, sh.Server)
	assert.Equal(t, "theowner", sh.Owner)
	assert.Equal(t, "True", string(cond(sh.Conditions).Status))
	require.NotNil(t, sh.LastSyncedAt)
	assert.Equal(t, []users.LibraryStatus{
		{Key: "1", ID: 10, Title: "Movies", Type: "movie", Ratings: []string{"G", "PG", "PG-13", "R"}, Labels: []string{"kids"}},
		{Key: "2", ID: 11, Title: "TV", Type: "show", Ratings: []string{"TV-14", "TV-MA", "TV-Y"}},
		{Key: "3", ID: 12, Title: "Music", Type: "artist", Labels: []string{"live"}},
	}, sh.Libraries)

	// bob's share and dan's pending one and eve's invite are no PlexUser's;
	// alice, carol (another server's) and frank (another server's invite)
	// are not listed.
	require.Len(t, sh.Unmanaged, 3)
	byName := map[string]users.UnmanagedUser{}
	for _, u := range sh.Unmanaged {
		byName[u.Username] = u
	}
	assert.Equal(t, users.StateActive, byName["bob"].State)
	assert.Equal(t, []string{"TV"}, byName["bob"].Share.Libraries)
	assert.True(t, byName["bob"].Share.AllowDownloads)
	assert.Equal(t, []string{"TV-Y"}, byName["bob"].Share.Restrictions.Television.AllowRatings)
	assert.Equal(t, users.StateInvited, byName["dan"].State)
	assert.Equal(t, users.StateInvited, byName["eve"].State)
	assert.Equal(t, int64(31), byName["eve"].ID)

	for _, w := range h.tv.writes() {
		assert.NotContains(t, w.Path, "/88", "bob's share is never changed")
		assert.NotContains(t, w.Path, "/100")
		assert.NotContains(t, w.Path, "/31")
	}
	// alice (matched by her email, case folded) is a PlexUser's and an
	// invite for her is hers.
	assert.Equal(t, users.StateActive, h.status(t, "alice").State)
}

func TestTheFinalizerIsAddedToALiveUserAndLeavesOthersAlone(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{})))
	h.pass(t)
	assert.Equal(t, []string{users.Finalizer}, h.user(t, "alice").GetFinalizers())
}

func TestAnAcceptedShareOutsideAPlexUserIsNeverChanged(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{})))
	bob := tvUser{ID: 6, Username: "bob", Shares: []tvShare{{ID: 88, Machine: machine}}}
	h.tv.users = []tvUser{bob}
	h.pass(t)
	for _, w := range h.tv.writes() {
		assert.Equal(t, "POST", w.Method, "only alice is invited: %s %s", w.Method, w.Path)
	}
}

func TestRunWaitsForTheCRDsThenReconciles(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{})))
	h.disc.mu.Lock()
	h.disc.installed = false
	h.disc.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.ctrl.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, h.user(t, "alice").GetFinalizers(), "nothing is done before the CRDs are served")
	h.disc.mu.Lock()
	h.disc.installed = true
	h.disc.mu.Unlock()
	require.Eventually(t, func() bool { return h.tv.count("POST", "/api/servers/mach1/shared_servers") == 1 }, 5*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool { return len(h.user(t, "alice").GetFinalizers()) == 1 }, 5*time.Second, 20*time.Millisecond)
}

func TestWaitsForTheRBAC(t *testing.T) {
	h := newHarness(t, plexUser("alice", aliceSpec(map[string]any{})))
	var mu sync.Mutex
	granted := false
	h.ctrl.Allowed = func(context.Context) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return granted, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.ctrl.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 0, h.tv.count("GET", "/api/users"))
	mu.Lock()
	granted = true
	mu.Unlock()
	require.Eventually(t, func() bool { return h.tv.count("GET", "/api/users") > 0 }, 5*time.Second, 20*time.Millisecond)
}
