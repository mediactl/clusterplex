package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mediactl/clusterplex/pkg/mediaproxy"
	plexroute "github.com/mediactl/clusterplex/pkg/plex/route"
)

const (
	// ownerAskTimeout bounds one round of asking every pod. A player's
	// request waits on it, once per session per proxy.
	ownerAskTimeout = 2 * time.Second
	// ownerTTL is how long an owner is remembered after its last use. A
	// live session or a transcode keeps its pod for its whole life, and a
	// player asks every second or so while it plays.
	ownerTTL = 10 * time.Minute
	// ownerMissTTL is how long a session no pod holds is remembered as
	// such: long enough that the requests of a transcode being started
	// (decision, start, the first segments) do not each ask every pod, short
	// enough that one that has started is found.
	ownerMissTTL = 2 * time.Second
	// ownerSweepAt is the entry count past which expired entries are swept.
	ownerSweepAt = 4096
)

// Kinds of session a pod can hold, as the manager's holds endpoint names
// them.
const (
	ownedLive      = "live"
	ownedTranscode = "transcode"
)

// Owners finds the pod whose Plex holds a session, by asking each pod's
// manager (mediaproxy.HoldsPath), and remembers the answer.
//
// A hash cannot place a Live TV play: the tune that makes the live session
// lands where its client hashes, and the transcode that plays it, whose id
// is unrelated, hashes elsewhere. Several proxies share no memory, and
// whichever one a request reaches has to find the same pod, so the pods
// are asked rather than a proxy's own history trusted alone.
type Owners struct {
	// Targets returns the pods serving now.
	Targets func() []plexroute.Target
	Client  *http.Client

	now   func() time.Time
	mu    sync.Mutex
	known map[string]owned
}

// owned is a remembered answer: the pod, or "" for a session no pod held.
type owned struct {
	pod   string
	until time.Time
}

// Find returns the pod holding the session, or "" when none does or none
// could say.
func (o *Owners) Find(ctx context.Context, kind, id string) string {
	key := kind + "/" + id
	now := o.clock()
	o.mu.Lock()
	if e, ok := o.known[key]; ok && now.Before(e.until) {
		if e.pod != "" {
			e.until = now.Add(ownerTTL)
			o.known[key] = e
		}
		o.mu.Unlock()
		return e.pod
	}
	o.mu.Unlock()

	pod, answered := o.ask(ctx, kind, id)
	if pod != "" {
		o.Remember(kind, id, pod)
	} else if answered {
		o.store(key, owned{until: o.clock().Add(ownerMissTTL)})
	}
	return pod
}

// Remember records that pod holds the session: the transcode of a live
// session is started on the pod holding the live session, so its segments,
// which name only the transcode, follow without asking.
func (o *Owners) Remember(kind, id, pod string) {
	o.store(kind+"/"+id, owned{pod: pod, until: o.clock().Add(ownerTTL)})
}

// Forget drops what is known of a pod's sessions, as when it stops
// serving: they ended with its Plex.
func (o *Owners) Forget(pod string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, e := range o.known {
		if e.pod == pod {
			delete(o.known, k)
		}
	}
}

func (o *Owners) store(key string, e owned) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.known == nil {
		o.known = map[string]owned{}
	}
	if len(o.known) >= ownerSweepAt {
		now := o.clock()
		for k, old := range o.known {
			if !now.Before(old.until) {
				delete(o.known, k)
			}
		}
	}
	o.known[key] = e
}

// ask puts the question to every serving pod at once and returns the first
// that holds the session. answered is false when no pod could say, which
// is not remembered as a miss.
func (o *Owners) ask(ctx context.Context, kind, id string) (pod string, answered bool) {
	targets := o.Targets()
	if len(targets) == 0 {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, ownerAskTimeout)
	defer cancel()
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: ownerAskTimeout}
	}

	type answer struct {
		pod  string
		code int
	}
	answers := make(chan answer, len(targets))
	asked := 0
	for _, t := range targets {
		if t.Manager == "" {
			continue
		}
		asked++
		go func(t plexroute.Target) {
			u := strings.TrimSuffix(t.Manager, "/") + mediaproxy.HoldsPath + "?" + url.Values{kind: {id}}.Encode()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if err != nil {
				answers <- answer{pod: t.Pod}
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				answers <- answer{pod: t.Pod}
				return
			}
			_ = resp.Body.Close()
			answers <- answer{pod: t.Pod, code: resp.StatusCode}
		}(t)
	}
	misses := 0
	for range asked {
		select {
		case a := <-answers:
			switch a.code {
			case http.StatusOK:
				return a.pod, true
			case http.StatusNotFound:
				misses++
			}
		case <-ctx.Done():
			return "", false
		}
	}
	return "", asked > 0 && misses == asked
}

func (o *Owners) clock() time.Time {
	if o.now != nil {
		return o.now()
	}
	return time.Now()
}

// pinned returns the pod a request has to reach because its Plex holds the
// request's session, or "" for one the ring may place.
//
// A request naming a live session goes where it lives, and a transcode it
// starts is remembered there. One naming only a transcode goes to the pod
// running it. Neither found, the ring decides by the client, as it decides a
// library transcode's start (upstream remembers where).
func (o *Owners) pinned(ctx context.Context, rt mediaproxy.Route) string {
	if rt.Live != "" {
		pod := o.Find(ctx, ownedLive, rt.Live)
		if pod != "" && rt.Transcode != "" {
			o.Remember(ownedTranscode, rt.Transcode, pod)
		}
		if pod != "" {
			return pod
		}
	}
	if rt.Transcode != "" {
		return o.Find(ctx, ownedTranscode, rt.Transcode)
	}
	return ""
}

// upstream picks the Plex a request is forwarded to: the pod holding its
// session when one does, else the ring's pod for its key, waiting out a
// failover.
func upstream(
	owners *Owners,
	target func(pod string) (plexroute.Target, bool),
	await func(ctx context.Context, key string) (plexroute.Target, error),
) func(context.Context, mediaproxy.Route) (string, error) {
	return func(ctx context.Context, rt mediaproxy.Route) (string, error) {
		if pod := owners.pinned(ctx, rt); pod != "" {
			if t, ok := target(pod); ok {
				return "http://" + t.Address, nil
			}
		}
		t, err := await(ctx, rt.Key)
		if err != nil {
			return "", err
		}
		// A transcode placed by its client, as a decision or a start is,
		// runs on that client's pod. Its segments name only the transcode,
		// whose id hashes elsewhere: remembered, this proxy sends them
		// there without asking, and any other asks the pod, which lists the
		// transcode by the time its start has answered.
		if rt.Transcode != "" && rt.Key != rt.Transcode {
			owners.Remember(ownedTranscode, rt.Transcode, t.Pod)
		}
		return "http://" + t.Address, nil
	}
}
