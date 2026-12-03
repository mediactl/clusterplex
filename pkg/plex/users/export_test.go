package users

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

// PassOnce is one pass over what the cluster holds now, without the
// informers and their timing.
func (c *Controller) PassOnce(ctx context.Context) error {
	c.init()
	fill := func(store cache.Store, list func() ([]any, error)) error {
		items, err := list()
		if err != nil {
			return err
		}
		for _, it := range items {
			if err := store.Add(it); err != nil {
				return err
			}
		}
		return nil
	}
	users, sharings := cache.NewStore(cache.MetaNamespaceKeyFunc), cache.NewStore(cache.MetaNamespaceKeyFunc)
	for _, p := range []struct {
		store cache.Store
		gvr   func() ([]any, error)
	}{
		{users, func() ([]any, error) {
			l, err := c.Dynamic.Resource(UserGVR).Namespace(c.Namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			var out []any
			for i := range l.Items {
				out = append(out, &l.Items[i])
			}
			return out, nil
		}},
		{sharings, func() ([]any, error) {
			l, err := c.Dynamic.Resource(SharingGVR).Namespace(c.Namespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			var out []any
			for i := range l.Items {
				out = append(out, &l.Items[i])
			}
			return out, nil
		}},
	} {
		if err := fill(p.store, p.gvr); err != nil {
			return err
		}
	}
	c.pass(ctx, users, sharings)
	return nil
}
