package mediaproxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func request(t *testing.T, target string, headers map[string]string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func TestSessionKeyPrefersTheDevice(t *testing.T) {
	// Every request of a play names the device; not every one names the
	// playback session.
	r := request(t, "/library/metadata/1", map[string]string{
		"X-Plex-Session-Identifier": "session-1",
		"X-Plex-Client-Identifier":  "device-1",
	})
	assert.Equal(t, "device-1", SessionKey(r))
}

func TestSessionKeyFallsBackToThePlaybackSession(t *testing.T) {
	r := request(t, "/library/metadata/1", map[string]string{"X-Plex-Session-Identifier": "session-1"})
	assert.Equal(t, "session-1", SessionKey(r))
}

func TestSessionKeyReadsQueryParametersToo(t *testing.T) {
	// Plex's own transcoder passes these on the query string rather than as
	// headers, so a transcode would otherwise land on an unrelated pod.
	r := request(t, "/video/:/transcode/universal/start?session=abc123", nil)
	assert.Equal(t, "abc123", SessionKey(r))
}

func TestAHeaderBeatsAQueryParameter(t *testing.T) {
	r := request(t, "/x?X-Plex-Client-Identifier=from-query", map[string]string{
		"X-Plex-Client-Identifier": "from-header",
	})
	assert.Equal(t, "from-header", SessionKey(r))
}

func TestSessionKeyIsEmptyWhenNothingIdentifiesTheClient(t *testing.T) {
	assert.Empty(t, SessionKey(request(t, "/identity", nil)))
}

func TestSessionKeyIgnoresBlankValues(t *testing.T) {
	r := request(t, "/x", map[string]string{"X-Plex-Client-Identifier": "   "})
	assert.Empty(t, SessionKey(r))
}

func TestAPlayAndItsTimelinesHashAlike(t *testing.T) {
	// PMS makes a play's session from its transcode's start or from the
	// player's first timeline report, whichever reaches it first; both have
	// to reach the same Plex. The start names the transcode beside the
	// device, as headers or, on a URL handed to a media player, as query
	// parameters; the timeline names only the item and the device.
	timeline := request(t, "/:/timeline?ratingKey=1&key=%2Flibrary%2Fmetadata%2F1&state=playing&time=10000", map[string]string{
		"X-Plex-Client-Identifier":  "device-1",
		"X-Plex-Session-Identifier": "playback-1",
	})
	for name, start := range map[string]*http.Request{
		"headers": request(t, "/video/:/transcode/universal/start.m3u8?session=abc123&path=%2Flibrary%2Fmetadata%2F1", map[string]string{
			"X-Plex-Client-Identifier":  "device-1",
			"X-Plex-Session-Identifier": "playback-1",
		}),
		"query": request(t, "/video/:/transcode/universal/start.mpd?session=abc123&path=%2Flibrary%2Fmetadata%2F1&X-Plex-Client-Identifier=device-1&X-Plex-Session-Identifier=other", nil),
	} {
		assert.Equal(t, "device-1", SessionKey(start), name)
		assert.Equal(t, SessionKey(timeline), SessionKey(start), name)
	}
}

func TestSessionKeyReadsTheTranscodeSessionFromThePath(t *testing.T) {
	for path, want := range map[string]string{
		"/video/:/transcode/universal/session/abc123/base/index.m3u8": "abc123",
		"/video/:/transcode/universal/session/abc123/0/header":        "abc123",
		"/music/:/transcode/universal/session/m-1/base/00000.ts":      "m-1",
		"/video/:/transcode/universal/session/":                       "",
		"/video/:/transcode/universal/start.mpd":                      "",
		"/library/sections/1/session/abc123":                          "",
		"/livetv/sessions/abc123/key/index.m3u8":                      "",
	} {
		assert.Equal(t, want, SessionKey(request(t, path, nil)), path)
	}
}

func TestTheDeviceBeatsTheTranscodeSession(t *testing.T) {
	r := request(t, "/video/:/transcode/universal/session/abc123/base/00001.ts", map[string]string{
		"X-Plex-Client-Identifier": "device-1",
	})
	assert.Equal(t, "device-1", SessionKey(r))
	assert.Equal(t, "abc123", RouteOf(r).Transcode, "the proxy still looks for the pod running it")
}

func TestRouteOfNamesTheLiveSessionWhereverTheRequestCarriesIt(t *testing.T) {
	for target, want := range map[string]Route{
		// A player reading the live session directly.
		"/livetv/sessions/79290666-a30d/t55ke0ps/index.m3u8": {Live: "79290666-a30d"},
		// A transcode of it: the item a live play names is its session.
		"/video/:/transcode/universal/start.mpd?path=%2Flivetv%2Fsessions%2F79290666-a30d&session=b3ub8tqf":                   {Key: "b3ub8tqf", Live: "79290666-a30d", Transcode: "b3ub8tqf"},
		"/video/:/transcode/universal/decision?path=%2Flivetv%2Fsessions%2F79290666-a30d%2Fkey%2Findex.m3u8&session=b3ub8tqf": {Key: "b3ub8tqf", Live: "79290666-a30d", Transcode: "b3ub8tqf"},
		// A player's timeline while it watches.
		"/:/timeline?key=%2Flivetv%2Fsessions%2F79290666-a30d&state=playing": {Live: "79290666-a30d"},
		// Its segments name only the transcode.
		"/video/:/transcode/universal/session/b3ub8tqf/0/00001.m4s": {Key: "b3ub8tqf", Transcode: "b3ub8tqf"},
		// A library item names neither.
		"/video/:/transcode/universal/start.m3u8?path=%2Flibrary%2Fmetadata%2F1&session=abc": {Key: "abc", Transcode: "abc"},
		"/library/metadata/1": {},
	} {
		assert.Equal(t, want, RouteOf(request(t, target, nil)), target)
	}
}

func TestATuneNamesNoSession(t *testing.T) {
	// The live session does not exist until the tune makes it: the tune is
	// placed by its client like any other request, and whichever Plex
	// answers it holds the session.
	r := request(t, "/livetv/dvrs/1/channels/101/tune", map[string]string{"X-Plex-Client-Identifier": "device-1"})
	assert.Equal(t, Route{Key: "device-1"}, RouteOf(r))
}
