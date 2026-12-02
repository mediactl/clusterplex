package clustarrlib

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Notifier is one LISTEN connection the sources of a pool share. Under
// clustarr's contract role a process may hold few connections (the role's
// limit is 4, and two leaders overlap during a roll), so the kinds do not
// each hold their own: this one, and one for reads.
type Notifier struct {
	pool *pgxpool.Pool
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
}

// NewNotifier listens on pool's channel "library" until ctx ends,
// reconnecting when the connection is lost.
func NewNotifier(ctx context.Context, pool *pgxpool.Pool) *Notifier {
	n := &Notifier{pool: pool, subs: map[string]map[chan struct{}]struct{}{}}
	go n.run(ctx)
	return n
}

// subscribe answers a channel signalled when clustarr notifies of a write
// to kind, at once (a read to start from), and after every reconnect (a
// notification may have been missed); it is released when ctx ends.
func (n *Notifier) subscribe(ctx context.Context, kind string) <-chan struct{} {
	ch := make(chan struct{}, 1)
	ch <- struct{}{}
	n.mu.Lock()
	if n.subs[kind] == nil {
		n.subs[kind] = map[chan struct{}]struct{}{}
	}
	n.subs[kind][ch] = struct{}{}
	n.mu.Unlock()
	go func() {
		<-ctx.Done()
		n.mu.Lock()
		delete(n.subs[kind], ch)
		n.mu.Unlock()
	}()
	return ch
}

func (n *Notifier) signal(kind string, all bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, set := range n.subs {
		if !all && k != kind {
			continue
		}
		for ch := range set {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

func (n *Notifier) run(ctx context.Context) {
	for ctx.Err() == nil {
		func() {
			conn, err := n.pool.Acquire(ctx)
			if err != nil {
				return
			}
			defer conn.Release()
			if _, err := conn.Exec(ctx, `LISTEN library`); err != nil {
				return
			}
			defer func() { _, _ = conn.Exec(context.Background(), `UNLISTEN library`) }()
			n.signal("", true)
			for {
				note, err := conn.Conn().WaitForNotification(ctx)
				if err != nil {
					return
				}
				n.signal(note.Payload, false)
			}
		}()
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}
