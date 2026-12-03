package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/events"
)

func TestCollectionArtBase(t *testing.T) {
	for in, want := range map[string]string{
		"https://clustarr.k8s.appkins.io":  "https://clustarr.k8s.appkins.io/art/",
		"https://clustarr.k8s.appkins.io/": "https://clustarr.k8s.appkins.io/art/",
		"":                                 "",
	} {
		assert.Equal(t, want, collectionArtBase(in), in)
	}
}

func TestCollectionEventsLandOnThePlexCollection(t *testing.T) {
	rec := events.NewFakeRecorder(4)
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "PlexCollection",
		"metadata": map[string]any{"name": "up", "namespace": "clustarr-system", "uid": "u1"},
	}}
	recordCollectionEvent(rec, obj, true, "UnknownValue", "the library has no genre \"Nope\"")
	recordCollectionEvent(rec, obj, false, "Adopted", "adopted Plex's collection \"UP\"")
	assert.Equal(t, `Warning UnknownValue the library has no genre "Nope"`, <-rec.Events)
	assert.Equal(t, `Normal Adopted adopted Plex's collection "UP"`, <-rec.Events)
}

func TestCollectionsAccessAsksForEveryVerb(t *testing.T) {
	cs := k8sfake.NewClientset()
	grants := map[string]bool{"list plexcollections": true, "watch plexcollections": true, "patch plexcollections": true}
	var asked []string
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(a clienttesting.Action) (bool, runtime.Object, error) {
		r := a.(clienttesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		ra := r.Spec.ResourceAttributes
		key := ra.Verb + " " + ra.Resource
		if ra.Subresource != "" {
			key += "/" + ra.Subresource
		}
		asked = append(asked, key+" in "+ra.Namespace+" ("+ra.Group+")")
		r.Status.Allowed = grants[key]
		return true, r, nil
	})
	allowed := collectionsAccess(cs, "clustarr-system")

	ok, err := allowed(t.Context())
	require.NoError(t, err)
	assert.False(t, ok, "no patch on the status")
	assert.Contains(t, asked, "patch plexcollections/status in clustarr-system (catalog.clustarr.io)")

	grants["patch plexcollections/status"] = true
	ok, err = allowed(t.Context())
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestHubLayoutEventsLandOnThePlexHubLayout(t *testing.T) {
	rec := events.NewFakeRecorder(2)
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.clustarr.io/v1alpha1", "kind": "PlexHubLayout",
		"metadata": map[string]any{"name": "movies", "namespace": "clustarr-system", "uid": "u2"},
	}}
	recordCollectionEvent(rec, obj, false, "Applied", "applied to Plex: order")
	assert.Equal(t, "Normal Applied applied to Plex: order", <-rec.Events)
}

func TestHubLayoutsAccessAsksForTheStatusAndTheCollections(t *testing.T) {
	cs := k8sfake.NewClientset()
	grants := map[string]bool{
		"get plexhublayouts": true, "list plexhublayouts": true, "watch plexhublayouts": true,
		"list plexcollections": true, "watch plexcollections": true,
	}
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(a clienttesting.Action) (bool, runtime.Object, error) {
		r := a.(clienttesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		ra := r.Spec.ResourceAttributes
		key := ra.Verb + " " + ra.Resource
		if ra.Subresource != "" {
			key += "/" + ra.Subresource
		}
		r.Status.Allowed = grants[key] && ra.Group == "catalog.clustarr.io" && ra.Namespace == "clustarr-system"
		return true, r, nil
	})
	allowed := hubLayoutsAccess(cs, "clustarr-system")

	ok, err := allowed(t.Context())
	require.NoError(t, err)
	assert.False(t, ok, "no patch on the status: a chart older than the image")

	grants["patch plexhublayouts/status"] = true
	ok, err = allowed(t.Context())
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestUsersAccessAsksForPlexUsersAndPlexSharings(t *testing.T) {
	cs := k8sfake.NewClientset()
	var asked []string
	denied := ""
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(a clienttesting.Action) (bool, runtime.Object, error) {
		r := a.(clienttesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		ra := r.Spec.ResourceAttributes
		key := ra.Verb + " " + ra.Resource
		if ra.Subresource != "" {
			key += "/" + ra.Subresource
		}
		asked = append(asked, key)
		r.Status.Allowed = key != denied
		return true, r, nil
	})
	allowed := usersAccess(cs, "clustarr-system")
	denied = "patch plexsharings/status"
	ok, err := allowed(t.Context())
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Contains(t, asked, "patch plexusers")
	assert.Contains(t, asked, "patch plexusers/status")
	assert.Contains(t, asked, "watch plexsharings")
	denied = ""
	ok, err = allowed(t.Context())
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestUsersAreReconciledUnlessSwitchedOff(t *testing.T) {
	off, on := false, true
	for name, tc := range map[string]struct {
		c    ClustarrConfig
		want bool
	}{
		"integration off":        {ClustarrConfig{}, false},
		"unset is on":            {ClustarrConfig{Enabled: true}, true},
		"explicitly on":          {ClustarrConfig{Enabled: true, Users: &on}, true},
		"switched off":           {ClustarrConfig{Enabled: true, Users: &off}, false},
		"on without integration": {ClustarrConfig{Users: &on}, false},
	} {
		assert.Equal(t, tc.want, tc.c.ReconcilesUsers(), name)
	}
}
