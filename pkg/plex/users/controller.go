package users

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
)

const (
	passTimeout  = 5 * time.Minute
	defaultEvery = 5 * time.Minute
	defaultRetry = time.Minute
)

// Controller reconciles one namespace's PlexUsers and PlexSharings into
// plex.tv and Plex, on the Lease holder alone.
type Controller struct {
	Dynamic   dynamic.Interface
	Discovery discovery.DiscoveryInterface
	Namespace string
	Syncer    *Syncer
	// Record records an Event on a resource; nil records none.
	Record func(obj *unstructured.Unstructured, warning bool, reason, msg string)
	// Every is how often a pass runs besides on a change. Default 5m.
	Every time.Duration
	// Retry is how often a missing CRD, or access to it, is looked for
	// again. Default 1m.
	Retry time.Duration
	// Allowed reports whether this pod may list, watch and patch the
	// namespace's PlexUsers and PlexSharings and patch their status; nil is
	// allowed.
	Allowed func(ctx context.Context) (bool, error)
	Logger  *slog.Logger

	once sync.Once
	poke chan struct{}
}

func (c *Controller) init() { c.once.Do(func() { c.poke = make(chan struct{}, 1) }) }

// mark asks for a pass.
func (c *Controller) mark() {
	c.init()
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// Run reconciles until ctx ends: a pass at each Every and soon after a
// PlexUser or PlexSharing is added, its spec changes or its deletion begins.
// It waits for the CRDs and the RBAC first, which keeps a cluster without
// them from stalling anything else.
func (c *Controller) Run(ctx context.Context) error {
	c.init()
	every, retry := c.Every, c.Retry
	if every <= 0 {
		every = defaultEvery
	}
	if retry <= 0 {
		retry = defaultRetry
	}
	for logged := ""; ; {
		why := ""
		switch missing := c.missing(); {
		case len(missing) > 0:
			why = strings.Join(missing, " and ") + ".catalog.clustarr.io is not installed; Plex users wait for it"
		case !c.allowed(ctx):
			why = "this pod's RBAC grants no list, watch and patch on plexusers and plexsharings (a chart older than the image); Plex users wait for it"
		}
		if why == "" {
			break
		}
		if why != logged {
			c.Logger.Info(why, "retry", retry)
			logged = why
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retry):
		}
	}

	f := dynamicinformer.NewFilteredDynamicSharedInformerFactory(c.Dynamic, 0, c.Namespace, nil)
	users := f.ForResource(UserGVR).Informer()
	sharings := f.ForResource(SharingGVR).Informer()
	handler := cache.ResourceEventHandlerFuncs{
		AddFunc: func(any) { c.mark() },
		// A status write -- this controller's own -- changes neither the
		// generation nor the deletion, and wakes nothing.
		UpdateFunc: func(o, n any) {
			old, ok1 := o.(*unstructured.Unstructured)
			cur, ok2 := n.(*unstructured.Unstructured)
			if ok1 && ok2 && (old.GetGeneration() != cur.GetGeneration() || old.GetDeletionTimestamp() == nil && cur.GetDeletionTimestamp() != nil) {
				c.mark()
			}
		},
		DeleteFunc: func(any) { c.mark() },
	}
	for _, inf := range []cache.SharedIndexInformer{users, sharings} {
		if _, err := inf.AddEventHandler(handler); err != nil {
			return err
		}
	}
	f.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), users.HasSynced, sharings.HasSynced) {
		return nil
	}
	c.Logger.Info("reconciling Plex users", "namespace", c.Namespace, "every", every)
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		c.pass(ctx, users.GetStore(), sharings.GetStore())
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-c.poke:
		}
	}
}

func (c *Controller) allowed(ctx context.Context) bool {
	if c.Allowed == nil {
		return true
	}
	ok, err := c.Allowed(ctx)
	if err != nil {
		c.Logger.Warn("ask whether this pod may reconcile plexusers", "err", err)
		return false
	}
	return ok
}

// missing are the resources the cluster does not serve.
func (c *Controller) missing() []string {
	rl, err := c.Discovery.ServerResourcesForGroupVersion(UserGVR.GroupVersion().String())
	if err != nil {
		if !apierrors.IsNotFound(err) {
			c.Logger.Warn("look for plexusers.catalog.clustarr.io", "err", err)
		}
		return []string{UserGVR.Resource, SharingGVR.Resource}
	}
	var out []string
	for _, want := range []string{UserGVR.Resource, SharingGVR.Resource} {
		if !slices.ContainsFunc(rl.APIResources, func(r metav1.APIResource) bool { return r.Name == want }) {
			out = append(out, want)
		}
	}
	return out
}

func objects(store cache.Store) []*unstructured.Unstructured {
	var objs []*unstructured.Unstructured
	for _, o := range store.List() {
		if u, ok := o.(*unstructured.Unstructured); ok {
			objs = append(objs, u)
		}
	}
	slices.SortFunc(objs, func(a, b *unstructured.Unstructured) int {
		if c := a.GetCreationTimestamp().Compare(b.GetCreationTimestamp().Time); c != 0 {
			return c
		}
		return strings.Compare(a.GetName(), b.GetName())
	})
	return objs
}

// pass is the design's steps 1 to 4: what plex.tv and Plex hold is read
// once, then every PlexUser and every PlexSharing is reconciled against it.
func (c *Controller) pass(ctx context.Context, userStore, sharingStore cache.Store) {
	users, sharings := objects(userStore), objects(sharingStore)
	if len(users) == 0 && len(sharings) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	w, loadErr := c.Syncer.load(ctx)
	if loadErr != nil {
		c.Logger.Warn("read plex.tv and Plex", "err", loadErr)
	}
	var m matched
	if w != nil {
		refs := make([]*userRef, 0, len(users))
		for _, u := range users {
			account, _, _ := unstructured.NestedString(u.Object, "spec", "account")
			refs = append(refs, &userRef{Account: account, ID: StatusOf[UserStatus](u).ID})
		}
		m = w.matchedBy(refs)
	}
	for _, u := range users {
		if ctx.Err() != nil {
			return
		}
		c.reconcileUser(ctx, u.GetName(), w, loadErr)
	}
	for _, sh := range sharings {
		if ctx.Err() != nil {
			return
		}
		c.reconcileSharing(ctx, sh.GetName(), w, loadErr, m)
	}
}

// reconcileUser is one PlexUser, read afresh so its status is the last
// written: its deletion, its finalizer, or a sync; then its status and Events.
func (c *Controller) reconcileUser(ctx context.Context, name string, w *world, loadErr error) {
	log := c.Logger.With("user", c.Namespace+"/"+name)
	res := c.Dynamic.Resource(UserGVR).Namespace(c.Namespace)
	u, err := res.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			log.Warn("read the PlexUser", "err", err)
		}
		return
	}
	finalized := slices.Contains(u.GetFinalizers(), Finalizer)
	if u.GetDeletionTimestamp() != nil {
		if !finalized {
			return
		}
		if loadErr != nil {
			log.Warn("remove the share; the finalizer stays", "err", loadErr)
			c.record(u, true, ReasonPlexUnavailable, "could not reach plex.tv to remove the share: "+loadErr.Error())
			return
		}
		if err := c.Syncer.removeUser(ctx, w, u); err != nil {
			log.Warn("remove the share; the finalizer stays", "err", err)
			c.record(u, true, ReasonPlexUnavailable, "could not remove the share: "+err.Error())
			return
		}
		if err := c.applyFinalizers(ctx, u, nil); err != nil {
			log.Warn("release the finalizer", "err", err)
			return
		}
		log.Info("deleted; the share is removed from plex.tv")
		c.record(u, false, "Deleted", "removed the share (or cancelled the invite) on plex.tv")
		return
	}
	if !finalized {
		if err := c.applyFinalizers(ctx, u, []string{Finalizer}); err != nil {
			log.Warn("add the finalizer", "err", err)
			return
		}
	}
	prev := StatusOf[UserStatus](u)
	var (
		st UserStatus
		v  Verdict
	)
	if loadErr != nil {
		st, v = unavailable(prev, loadErr)
	} else {
		st, v = c.Syncer.syncUser(ctx, w, u)
	}
	prevCond := syncedOf(prev)
	if v.Reason != ReasonPlexUnavailable {
		now := metav1.NewTime(c.Syncer.now().UTC())
		st.LastSyncedAt = &now
	}
	st.Conditions = []metav1.Condition{condition(prevCond, v, u.GetGeneration(), c.Syncer.now())}
	if err := c.applyStatus(ctx, UserGVR, "PlexUser", u, &st); err != nil {
		log.Warn("write the PlexUser's status", "err", err)
	}
	if prevCond == nil || prevCond.Reason != v.Reason || prev.State != st.State {
		if st.State != prev.State {
			log.Info("PlexUser state", "state", st.State, "reason", v.Reason, "message", v.Message)
		}
		if !Healthy(v.Reason) {
			log.Warn("the PlexUser is not in sync", "reason", v.Reason, "message", v.Message)
		}
		c.record(u, !Healthy(v.Reason), v.Reason, v.Message)
	} else if strings.HasPrefix(v.Message, "brought ") {
		log.Info("brought plex.tv to the spec", "message", v.Message)
		c.record(u, false, "Applied", v.Message)
	}
}

// reconcileSharing is one PlexSharing's status.
func (c *Controller) reconcileSharing(ctx context.Context, name string, w *world, loadErr error, m matched) {
	log := c.Logger.With("sharing", c.Namespace+"/"+name)
	u, err := c.Dynamic.Resource(SharingGVR).Namespace(c.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			log.Warn("read the PlexSharing", "err", err)
		}
		return
	}
	if u.GetDeletionTimestamp() != nil {
		return
	}
	prev := StatusOf[SharingStatus](u)
	st, v := c.Syncer.syncSharing(ctx, w, loadErr, prev, u.GetGeneration(), m)
	if v.Reason != ReasonPlexUnavailable {
		now := metav1.NewTime(c.Syncer.now().UTC())
		st.LastSyncedAt = &now
	}
	var prevCond *metav1.Condition
	for i := range prev.Conditions {
		if prev.Conditions[i].Type == conditionSynced {
			prevCond = &prev.Conditions[i]
		}
	}
	st.Conditions = []metav1.Condition{condition(prevCond, v, u.GetGeneration(), c.Syncer.now())}
	if err := c.applyStatus(ctx, SharingGVR, "PlexSharing", u, &st); err != nil {
		log.Warn("write the PlexSharing's status", "err", err)
	}
	if prevCond == nil || prevCond.Reason != v.Reason {
		if !Healthy(v.Reason) {
			log.Warn("the PlexSharing is not in sync", "reason", v.Reason, "message", v.Message)
			c.record(u, true, v.Reason, v.Message)
		}
	}
}

// condition is the Synced condition, its transition time kept while its
// status stays.
func condition(prev *metav1.Condition, v Verdict, gen int64, now time.Time) metav1.Condition {
	status := metav1.ConditionFalse
	if Healthy(v.Reason) {
		status = metav1.ConditionTrue
	}
	since := metav1.NewTime(now.UTC())
	if prev != nil && prev.Status == status && !prev.LastTransitionTime.IsZero() {
		since = prev.LastTransitionTime
	}
	msg := v.Message
	if len(msg) > maxConditionMessage {
		msg = msg[:maxConditionMessage]
	}
	return metav1.Condition{Type: conditionSynced, Status: status, Reason: v.Reason, Message: msg, LastTransitionTime: since, ObservedGeneration: gen}
}

func (c *Controller) applyFinalizers(ctx context.Context, u *unstructured.Unstructured, finalizers []string) error {
	list := make([]any, 0, len(finalizers))
	for _, f := range finalizers {
		list = append(list, f)
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": UserGVR.GroupVersion().String(), "kind": "PlexUser",
		"metadata": map[string]any{"name": u.GetName(), "namespace": u.GetNamespace(), "finalizers": list},
	}}
	_, err := c.Dynamic.Resource(UserGVR).Namespace(u.GetNamespace()).Apply(ctx, u.GetName(), obj, metav1.ApplyOptions{FieldManager: FieldManager, Force: true})
	return err
}

// applyStatus applies the whole status cluster-plex owns: a field left out
// is released.
func (c *Controller) applyStatus(ctx context.Context, gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, status any) error {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(status)
	if err != nil {
		return err
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": gvr.GroupVersion().String(), "kind": kind,
		"metadata": map[string]any{"name": u.GetName(), "namespace": u.GetNamespace()},
		"status":   m,
	}}
	_, err = c.Dynamic.Resource(gvr).Namespace(u.GetNamespace()).ApplyStatus(ctx, u.GetName(), obj, metav1.ApplyOptions{FieldManager: FieldManager, Force: true})
	return err
}

func (c *Controller) record(u *unstructured.Unstructured, warning bool, reason, msg string) {
	if c.Record != nil {
		c.Record(u, warning, reason, msg)
	}
}
