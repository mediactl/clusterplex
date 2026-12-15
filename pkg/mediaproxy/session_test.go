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

func TestSessionKeyPrefersTheMostSpecificIdentifier(t *testing.T) {
	// A device can hold several playback sessions, so the session identifier
	// pins more precisely than the device one.
	r := request(t, "/library/metadata/1", map[string]string{
		"X-Plex-Session-Identifier": "session-1",
		"X-Plex-Client-Identifier":  "device-1",
	})
	assert.Equal(t, "session-1", SessionKey(r))
}

func TestSessionKeyFallsBackToTheDevice(t *testing.T) {
	r := request(t, "/library/metadata/1", map[string]string{"X-Plex-Client-Identifier": "device-1"})
	assert.Equal(t, "device-1", SessionKey(r))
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

func TestATranscodeAndItsSegmentsHashAlike(t *testing.T) {
	// The start names the session on the query string beside the device's
	// headers; a player fetching the segments its playlist lists sends no
	// Plex headers at all. Both must reach the pod holding the segments.
	start := request(t, "/video/:/transcode/universal/start.m3u8?session=abc123&path=%2Flibrary%2Fmetadata%2F1", map[string]string{
		"X-Plex-Client-Identifier":  "device-1",
		"X-Plex-Session-Identifier": "playback-1",
	})
	segment := request(t, "/video/:/transcode/universal/session/abc123/base/00001.ts", nil)
	assert.Equal(t, "abc123", SessionKey(start))
	assert.Equal(t, SessionKey(start), SessionKey(segment))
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

func TestATranscodeSessionBeatsTheDevice(t *testing.T) {
	r := request(t, "/video/:/transcode/universal/session/abc123/base/00001.ts", map[string]string{
		"X-Plex-Client-Identifier": "device-1",
	})
	assert.Equal(t, "abc123", SessionKey(r))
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
