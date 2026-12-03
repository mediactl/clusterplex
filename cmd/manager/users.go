package main

import (
	"context"
	"net/http"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"

	"github.com/mediactl/clusterplex/pkg/logging"
	plexusers "github.com/mediactl/clusterplex/pkg/plex/users"
)

// usersTimeout bounds one plex.tv request.
const usersTimeout = 30 * time.Second

// usersLoop is the lease holder's Plex users work: clustarr's PlexUsers
// reconciled into plex.tv shares and invites, and its PlexSharings' status
// (the server's libraries and the shares no PlexUser declares) written, both
// by cluster-plex alone (clustarr's 2026-12-02 plex-users design). Only the
// lease holder reaches plex.tv, which is why this runs here.
func (m *Manager) usersLoop(ctx context.Context) {
	log := logging.SubsystemLogger(m.Logger, "users")
	broadcaster := events.NewBroadcaster(&events.EventSinkImpl{Interface: m.K8sClient.EventsV1()})
	broadcaster.StartRecordingToSink(ctx.Done())
	defer broadcaster.Shutdown()
	recorder := broadcaster.NewRecorder(scheme.Scheme, "cluster-plex")

	ctrl := &plexusers.Controller{
		Dynamic: m.Dynamic, Discovery: m.K8sClient.Discovery(), Namespace: m.Config.Clustarr.Namespace,
		Syncer: &plexusers.Syncer{
			PMS: plexusers.PMS{API: m.pms()},
			TV:  &plexusers.Client{Token: m.plexToken, ClientID: "cluster-plex-users", HTTP: &http.Client{Timeout: usersTimeout}},
			Now: time.Now,
		},
		Record: func(obj *unstructured.Unstructured, warning bool, reason, msg string) {
			recordCollectionEvent(recorder, obj, warning, reason, msg)
		},
		Allowed: usersAccess(m.K8sClient, m.Config.Clustarr.Namespace),
		Logger:  log,
	}
	if err := ctrl.Run(ctx); err != nil {
		log.Error("reconcile Plex users", "err", err)
	}
}

// usersAccess asks the apiserver whether this pod may do what the users
// controller does in namespace: get, list, watch and patch (the finalizer)
// PlexUsers and PlexSharings, and patch their status. A chart older than the
// image grants none of it, and the controller waits for it.
func usersAccess(cs kubernetes.Interface, namespace string) func(context.Context) (bool, error) {
	var checks []authorizationv1.ResourceAttributes
	for _, r := range []string{"plexusers", "plexsharings"} {
		for _, v := range []string{"get", "list", "watch", "patch"} {
			checks = append(checks, authorizationv1.ResourceAttributes{Verb: v, Resource: r})
		}
		checks = append(checks, authorizationv1.ResourceAttributes{Verb: "patch", Resource: r, Subresource: "status"})
	}
	return resourceAccess(cs, namespace, checks)
}
