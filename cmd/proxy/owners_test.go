package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/hashring"
	"github.com/mediactl/clusterplex/pkg/mediaproxy"
	plexroute "github.com/mediactl/clusterplex/pkg/plex/route"
)

// fakePod is one Plex pod: a manager answering the holds endpoint for the
// sessions its Plex holds, counting the questions.
type fakePod struct {
	name       string
	live       map[string]bool
	transcodes map[string]bool
	down       bool
	asked      atomic.Int32
	srv        *httptest.Server
}

func newFakePod(t *testing.T, name string) *fakePod {
	t.Helper()
	p := &fakePod{name: name, live: map[string]bool{}, transcodes: map[string]bool{}}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.asked.Add(1)
		require.Equal(t, mediaproxy.HoldsPath, r.URL.Path)
		switch {
		case p.down:
			w.WriteHeader(http.StatusBadGateway)
		case p.live[r.URL.Query().Get("live")], p.transcodes[r.URL.Query().Get("transcode")]:
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakePod) target() plexroute.Target {
	return plexroute.Target{Pod: p.name, Address: p.name + ":32400", Manager: p.srv.URL}
}

// cluster is three pods and a way to make one proxy over them: each call
// to proxy is a replica of its own, sharing nothing with the others.
type cluster struct {
	pods []*fakePod
	ring *hashring.Ring
}

func newCluster(t *testing.T) *cluster {
	t.Helper()
	c := &cluster{}
	for _, n := range []string{"plex-0", "plex-1", "plex-2"} {
		c.pods = append(c.pods, newFakePod(t, n))
	}
	c.ring = hashring.New("plex-0", "plex-1", "plex-2")
	return c
}

func (c *cluster) targets() []plexroute.Target {
	out := make([]plexroute.Target, 0, len(c.pods))
	for _, p := range c.pods {
		out = append(out, p.target())
	}
	return out
}

func (c *cluster) pod(name string) *fakePod {
	for _, p := range c.pods {
		if p.name == name {
			return p
		}
	}
	return nil
}

// proxy returns one proxy replica's choice of upstream for a request.
func (c *cluster) proxy() func(target string, header map[string]string) string {
	owners := &Owners{Targets: c.targets}
	pick := upstream(owners,
		func(pod string) (plexroute.Target, bool) {
			if p := c.pod(pod); p != nil {
				return p.target(), true
			}
			return plexroute.Target{}, false
		},
		func(_ context.Context, key string) (plexroute.Target, error) {
			return c.pod(c.ring.Locate(key)).target(), nil
		})
	return func(target string, header map[string]string) string {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		for k, v := range header {
			r.Header.Set(k, v)
		}
		base, err := pick(context.Background(), mediaproxy.RouteOf(r))
		if err != nil {
			return ""
		}
		return base[len("http://") : len(base)-len(":32400")]
	}
}

// keyAwayFrom returns a key the ring places on a different pod from pod.
func (c *cluster) keyAwayFrom(t *testing.T, pod, prefix string) string {
	t.Helper()
	for i := range 1000 {
		k := fmt.Sprintf("%s-%d", prefix, i)
		if c.ring.Locate(k) != pod {
			return k
		}
	}
	t.Fatal("no key away from " + pod)
	return ""
}

// TestALiveTVPlayFollowsTheTuneAcrossProxies: the tune lands on the pod its
// client hashes to and that Plex holds the live session. The transcode
// that plays it has an unrelated id that hashes elsewhere, and its start
// and segments reach other proxy replicas; every one of them reaches the
// tuning pod.
func TestALiveTVPlayFollowsTheTuneAcrossProxies(t *testing.T) {
	c := newCluster(t)
	device := map[string]string{"X-Plex-Client-Identifier": "device-1"}
	tuner := c.proxy()("/livetv/dvrs/1/channels/101/tune", device)
	c.pod(tuner).live["79290666-a30d"] = true

	transcode := c.keyAwayFrom(t, tuner, "b3ub8tqf")
	start := "/video/:/transcode/universal/start.mpd?path=%2Flivetv%2Fsessions%2F79290666-a30d&session=" + transcode
	assert.Equal(t, tuner, c.proxy()(start, device), "the start reaches the Plex holding the live session")
	c.pod(tuner).transcodes[transcode] = true

	segment := "/video/:/transcode/universal/session/" + transcode + "/0/00001.m4s"
	assert.Equal(t, tuner, c.proxy()(segment, nil), "a segment on a proxy that never saw the start")
	timeline := "/:/timeline?key=%2Flivetv%2Fsessions%2F79290666-a30d&state=playing"
	assert.Equal(t, tuner, c.proxy()(timeline, device), "the player's timeline")
}

// TestAProxyThatRoutedTheStartSendsItsSegmentsWithoutAsking: the start of a
// live transcode teaches its proxy where the transcode runs, before the
// tuning Plex lists it.
func TestAProxyThatRoutedTheStartSendsItsSegmentsWithoutAsking(t *testing.T) {
	c := newCluster(t)
	c.pod("plex-2").live["live-1"] = true
	transcode := c.keyAwayFrom(t, "plex-2", "t")
	proxy := c.proxy()
	assert.Equal(t, "plex-2", proxy("/video/:/transcode/universal/start.m3u8?path=%2Flivetv%2Fsessions%2Flive-1&session="+transcode, nil))

	before := c.pod("plex-2").asked.Load()
	assert.Equal(t, "plex-2", proxy("/video/:/transcode/universal/session/"+transcode+"/base/00001.ts", nil))
	assert.Equal(t, before, c.pod("plex-2").asked.Load(), "remembered, not asked")
}

// TestALibraryPlayStaysOnItsDevicesPod: a movie's decision, start,
// segments and timeline reports each reach a different proxy replica, as
// the Gateway's round robin sends them, and all reach the pod the device
// hashes to, though the transcode's id hashes elsewhere. Before this, the
// transcode ran where its id hashed and the timeline made a second session
// on the device's pod (talos, 2026-12-15).
func TestALibraryPlayStaysOnItsDevicesPod(t *testing.T) {
	c := newCluster(t)
	device := map[string]string{"X-Plex-Client-Identifier": "device-1"}
	want := c.ring.Locate("device-1")
	transcode := c.keyAwayFrom(t, want, "abc")
	q := "?path=%2Flibrary%2Fmetadata%2F1&session=" + transcode
	assert.Equal(t, want, c.proxy()("/video/:/transcode/universal/decision"+q, device), "decision")
	assert.Equal(t, want, c.proxy()("/video/:/transcode/universal/start.mpd"+q, device), "start")
	// The pod lists a transcode by the time its start has answered.
	c.pod(want).transcodes[transcode] = true
	assert.Equal(t, want, c.proxy()("/video/:/transcode/universal/session/"+transcode+"/0/00001.m4s", nil), "a segment, on a proxy that never saw the start")
	assert.Equal(t, want, c.proxy()("/:/timeline?ratingKey=1&key=%2Flibrary%2Fmetadata%2F1&state=playing", device), "the timeline")
	assert.Equal(t, want, c.proxy()("/video/:/transcode/universal/stop?session="+transcode, nil), "a stop naming only the transcode")
}

// TestAProxyThatPlacedALibraryStartSendsItsSegmentsWithoutAsking: the
// proxy that put a start on its device's pod sends the segments there
// before asking, even before the pod lists the transcode.
func TestAProxyThatPlacedALibraryStartSendsItsSegmentsWithoutAsking(t *testing.T) {
	c := newCluster(t)
	want := c.ring.Locate("device-1")
	transcode := c.keyAwayFrom(t, want, "abc")
	proxy := c.proxy()
	assert.Equal(t, want, proxy("/video/:/transcode/universal/start.m3u8?path=%2Flibrary%2Fmetadata%2F1&session="+transcode+"&X-Plex-Client-Identifier=device-1", nil))
	asked := c.pod(want).asked.Load()
	assert.Equal(t, want, proxy("/video/:/transcode/universal/session/"+transcode+"/base/00001.ts", nil))
	assert.Equal(t, asked, c.pod(want).asked.Load(), "remembered, not asked")
}

// TestAMissIsRememberedBriefly: a session no pod holds is asked about once
// in a burst, not once per request.
func TestAMissIsRememberedBriefly(t *testing.T) {
	c := newCluster(t)
	proxy := c.proxy()
	for range 5 {
		proxy("/video/:/transcode/universal/session/nobody/base/00001.ts", nil)
	}
	for _, p := range c.pods {
		assert.EqualValues(t, 1, p.asked.Load(), p.name)
	}
}

// TestAPodThatCannotSayIsNotAMiss: with a pod unable to ask its Plex the
// question stays open, and the next request asks again.
func TestAPodThatCannotSayIsNotAMiss(t *testing.T) {
	c := newCluster(t)
	c.pod("plex-1").down = true
	proxy := c.proxy()
	proxy("/livetv/sessions/live-9/k/index.m3u8", nil)
	proxy("/livetv/sessions/live-9/k/index.m3u8", nil)
	assert.EqualValues(t, 2, c.pod("plex-0").asked.Load())
}

// TestAGonePodsSessionsAreForgotten: a pod that stops serving took its
// sessions with it.
func TestAGonePodsSessionsAreForgotten(t *testing.T) {
	o := &Owners{Targets: func() []plexroute.Target { return nil }}
	o.Remember(ownedLive, "a", "plex-1")
	o.Remember(ownedLive, "b", "plex-2")
	o.Forget("plex-1")
	assert.Empty(t, o.Find(context.Background(), ownedLive, "a"))
	assert.Equal(t, "plex-2", o.Find(context.Background(), ownedLive, "b"))
}
