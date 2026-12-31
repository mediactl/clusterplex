package proxy

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// httpUpstream is a plain HTTP server that answers every request with its
// method and path, so the test can tell what reached it.
func httpUpstream(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "upstream "+r.Method+" "+r.URL.RequestURI())
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })
	return lis.Addr().String()
}

func startDiverting(t *testing.T, divert Divert) net.Addr {
	t.Helper()
	return startDivertingTo(t, divert, httpUpstream(t))
}

func startDivertingTo(t *testing.T, divert Divert, target string) net.Addr {
	t.Helper()
	p := &TCP{Logger: slog.New(slog.DiscardHandler), Listen: "127.0.0.1:0", Target: target, Divert: divert}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	addr, err := p.Start(ctx)
	require.NoError(t, err)
	return addr
}

func roundTrip(t *testing.T, addr net.Addr, raw string) (*http.Response, string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.Write([]byte(raw))
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

// A plain-HTTP request the divert claims is answered by it and never
// reaches Plex; one it declines is forwarded whole, body included; and
// bytes that are not HTTP at all (a TLS hello) pass through untouched.
func TestAPlainHTTPRequestIsDivertedWhenClaimedAndForwardedOtherwise(t *testing.T) {
	var seen []string
	addr := startDiverting(t, func(_ context.Context, r *http.Request) (*http.Response, bool) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		if r.URL.Path != "/library/sections/1/refresh" {
			return nil, false
		}
		return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{"X-Diverted": {"1"}}, Body: io.NopCloser(strings.NewReader("reconciled"))}, true
	})

	resp, body := roundTrip(t, addr, "POST /library/sections/1/refresh?force=1 HTTP/1.1\r\nHost: plex\r\nContent-Length: 0\r\n\r\n")
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	require.Equal(t, "1", resp.Header.Get("X-Diverted"))
	require.Equal(t, "reconciled", body)

	resp, body = roundTrip(t, addr, "POST /library/sections/2/refresh HTTP/1.1\r\nHost: plex\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 13\r\n\r\npath=%2Fx%2Fy")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "upstream POST /library/sections/2/refresh", body, "declined: forwarded to Plex with its body")

	_, body = roundTrip(t, addr, "GET /identity HTTP/1.1\r\nHost: plex\r\n\r\n")
	require.Equal(t, "upstream GET /identity", body, "not a scan: never offered to the divert")
	require.Equal(t, []string{"POST /library/sections/1/refresh?force=1 ", "POST /library/sections/2/refresh path=%2Fx%2Fy"}, seen)

	// A TLS client hello: not HTTP, so it reaches upstream byte for byte
	// (which answers it with a 400, being an HTTP server).
	conn, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.Write([]byte{0x16, 0x03, 0x01, 0x00, 0x05, 'h', 'e', 'l', 'l', 'o'})
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	buf := make([]byte, 12)
	n, _ := io.ReadAtLeast(conn, buf, 12)
	require.Equal(t, "HTTP/1.1 400", string(buf[:n]))
}

// Without a Divert the proxy is the byte pipe it always was.
func TestWithoutADivertEverythingIsForwarded(t *testing.T) {
	addr := startDiverting(t, nil)
	_, body := roundTrip(t, addr, "POST /library/sections/1/refresh HTTP/1.1\r\nHost: plex\r\nContent-Length: 0\r\n\r\n")
	require.Equal(t, "upstream POST /library/sections/1/refresh", body)
}

// I1: a plain-HTTP request the proxy read and forwarded is sent with
// Connection: close, so the client's next request opens a new connection
// and is examined in turn rather than slipping past the divert.
func TestAForwardedPlainHTTPRequestClosesTheConnectionAfterItsAnswer(t *testing.T) {
	addr := startDiverting(t, func(context.Context, *http.Request) (*http.Response, bool) { return nil, false })
	conn, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.Write([]byte("GET /identity HTTP/1.1\r\nHost: plex\r\n\r\nPOST /library/sections/1/refresh HTTP/1.1\r\nHost: plex\r\nContent-Length: 0\r\n\r\n"))
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	require.Equal(t, "upstream GET /identity", string(body))
	require.True(t, resp.Close, "Connection: close on the forwarded answer")
	_, err = http.ReadResponse(br, nil)
	require.Error(t, err, "the pipelined scan never reaches Plex on this connection")
}

// bodyUpstream is an upstream that reads each request's body and answers
// with its method, path and body length.
func bodyUpstream(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		_, _ = fmt.Fprintf(w, "upstream %s %s %d", r.Method, r.URL.RequestURI(), n)
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })
	return lis.Addr().String()
}

// Review of 2026-10-15, item 1: a scan whose request line is longer than
// the first bytes looked at -- a Plex client's X-Plex-* query parameters --
// is still offered to the divert, and so never reaches Plex.
func TestALongScanRequestLineIsDiverted(t *testing.T) {
	claimed := false
	addr := startDiverting(t, func(context.Context, *http.Request) (*http.Response, bool) {
		claimed = true
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("reconciled"))}, true
	})
	q := "?X-Plex-Product=Plex%20Web&X-Plex-Client-Identifier=" + strings.Repeat("a", 36) + "&X-Plex-Token=" + strings.Repeat("x", 20)
	_, body := roundTrip(t, addr, "GET /library/sections/1/refresh"+q+" HTTP/1.1\r\nHost: plex\r\n\r\n")
	require.True(t, claimed)
	require.Equal(t, "reconciled", body)
}

// Item 2: a plain-HTTP upload larger than the proxy's buffer reaches Plex
// whole: the proxy reads a request's head, never its body.
func TestALargePlainHTTPBodyReachesPlexWhole(t *testing.T) {
	addr := startDivertingTo(t, func(context.Context, *http.Request) (*http.Response, bool) { return nil, false }, bodyUpstream(t))
	conn, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	body := strings.Repeat("x", 2<<20)
	go func() {
		_, _ = fmt.Fprintf(conn, "POST /library/metadata/1/posters HTTP/1.1\r\nHost: plex\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	got, _ := io.ReadAll(resp.Body)
	require.Equal(t, fmt.Sprintf("upstream POST /library/metadata/1/posters %d", len(body)), string(got))
}

// Item 2: a client that waits for 100 Continue before sending its body gets
// it from Plex: the head is forwarded at once, not held for a body that
// will not come until Plex answers.
func TestAnExpectContinueUploadGetsPlexsContinue(t *testing.T) {
	addr := startDivertingTo(t, func(context.Context, *http.Request) (*http.Response, bool) { return nil, false }, bodyUpstream(t))
	conn, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = io.WriteString(conn, "PUT /library/metadata/1/art HTTP/1.1\r\nHost: plex\r\nContent-Length: 5\r\nExpect: 100-continue\r\n\r\n")
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "HTTP/1.1 100 Continue\r\n", line)
	_, _ = br.ReadString('\n') // the blank line after it
	_, err = io.WriteString(conn, "hello")
	require.NoError(t, err)
	resp, err := http.ReadResponse(br, nil)
	require.NoError(t, err)
	got, _ := io.ReadAll(resp.Body)
	require.Equal(t, "upstream PUT /library/metadata/1/art 5", string(got))
}

// A head too long to look at is not lost: it reaches Plex as it came.
func TestAHeadLongerThanTheBufferReachesPlexAsItCame(t *testing.T) {
	addr := startDiverting(t, func(context.Context, *http.Request) (*http.Response, bool) { return nil, false })
	_, body := roundTrip(t, addr, "GET /identity HTTP/1.1\r\nHost: plex\r\nX-Pad: "+strings.Repeat("p", bufSize)+"\r\n\r\n")
	require.Equal(t, "upstream GET /identity", body)
}

// closeAfter replaces the client's Connection header with close, keeps
// every other line and the line ending it found, and leaves an upgrade --
// a WebSocket -- untouched.
func TestCloseAfterSetsConnectionCloseExceptOnAnUpgrade(t *testing.T) {
	for _, tc := range []struct{ name, head, want string }{
		{"no Connection", "GET / HTTP/1.1\r\nHost: plex\r\n\r\n", "GET / HTTP/1.1\r\nHost: plex\r\nConnection: close\r\n\r\n"},
		{"keep-alive replaced", "GET / HTTP/1.1\r\nconnection: keep-alive\r\nHost: plex\r\n\r\n", "GET / HTTP/1.1\r\nHost: plex\r\nConnection: close\r\n\r\n"},
		{"bare LF", "GET / HTTP/1.1\nHost: plex\n\n", "GET / HTTP/1.1\nHost: plex\nConnection: close\n\n"},
		{"an upgrade", "GET /:/websockets/notifications HTTP/1.1\r\nConnection: keep-alive, Upgrade\r\nUpgrade: websocket\r\n\r\n", "GET /:/websockets/notifications HTTP/1.1\r\nConnection: keep-alive, Upgrade\r\nUpgrade: websocket\r\n\r\n"},
	} {
		require.Equal(t, tc.want, string(closeAfter([]byte(tc.head))), tc.name)
	}
}

func TestADoublyEncodedPlusInAGuideRequestIsEncodedOnce(t *testing.T) {
	head := []byte("GET /tv.plex.providers.epg.xmltv:106/all?type=1,4&beginsAt%3C=now&endsAt%3E=%252B1s&sort=beginsAt HTTP/1.1\r\nHost: x\r\n\r\n")
	want := "GET /tv.plex.providers.epg.xmltv:106/all?type=1,4&beginsAt%3C=now&endsAt%3E=%2B1s&sort=beginsAt HTTP/1.1\r\nHost: x\r\n\r\n"
	if got := string(singlyEncoded(head)); got != want {
		t.Errorf("got %q", got)
	}
	other := []byte("GET /library/metadata/1?title=a%252Bb HTTP/1.1\r\nHost: x\r\n\r\n")
	if got := singlyEncoded(other); string(got) != string(other) {
		t.Errorf("a request outside the guide was changed: %q", got)
	}
}

func TestAnXMLTVKeysOnceEncodedEscapesAreEncodedAgain(t *testing.T) {
	const pms = "/tv.plex.providers.epg.xmltv:106/metadata/tv%2Eplex%2Exmltv%3A%2F%2Fepisode%2FMartin%2520Hall%253A%2520Breaking%252080%2F1%2F2"
	const ios = "/tv.plex.providers.epg.xmltv:106/metadata/tv.plex.xmltv%3A%2F%2Fepisode%2FMartin%2520Hall%3A%2520Breaking%252080%2F1%2F2"
	const want = "/tv.plex.providers.epg.xmltv:106/metadata/tv.plex.xmltv%3A%2F%2Fepisode%2FMartin%2520Hall%253A%2520Breaking%252080%2F1%2F2"
	line := func(path string) []byte {
		return []byte("GET " + path + "?includeExtras=1&title=a%3Ab HTTP/1.1\r\nHost: x\r\n\r\n")
	}
	if got := singlyEncoded(line(ios)); string(got) != string(line(want)) {
		t.Errorf("the app's key:\n got %s", got)
	}
	if got := singlyEncoded(line(pms)); string(got) != string(line(pms)) {
		t.Errorf("PMS's own key was changed:\n got %s", got)
	}
}

// A request to Plex's photo transcoder is offered too (pkg/plexposters: a
// small poster is to be answered with clustarr's compact one), and one the
// divert declines reaches Plex as it came, its query whole.
func TestAPhotoTranscodeRequestIsOfferedAndForwardedWhenDeclined(t *testing.T) {
	var seen []string
	addr := startDiverting(t, func(_ context.Context, r *http.Request) (*http.Response, bool) {
		seen = append(seen, r.Method+" "+r.URL.Path+" width="+r.URL.Query().Get("width")+" platform="+r.Header.Get("X-Plex-Platform"))
		return nil, false
	})
	const uri = "/photo/:/transcode?width=300&height=450&minSize=1&upscale=1&url=%2Flibrary%2Fmetadata%2F7%2Fthumb%2F5&X-Plex-Token=t"
	resp, body := roundTrip(t, addr, "GET "+uri+" HTTP/1.1\r\nHost: plex\r\nX-Plex-Platform: iOS\r\n\r\n")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "upstream GET "+uri, body)
	require.Equal(t, []string{"GET /photo/:/transcode width=300 platform=iOS"}, seen)

	_, body = roundTrip(t, addr, "GET /photo/:/transcodes HTTP/1.1\r\nHost: plex\r\n\r\n")
	require.Equal(t, "upstream GET /photo/:/transcodes", body)
	require.Len(t, seen, 1, "only the transcoder's own path is offered")
}

// An image a divert answers a photo transcode request with (pkg/plexposters'
// compact poster) reaches the client whole, with the headers the divert
// gave it, and never reaches Plex.
func TestAClaimedPhotoTranscodeRequestIsAnsweredWithTheDivertsImage(t *testing.T) {
	image := bytes.Repeat([]byte{0xFF, 0xD8, 0x00, 0x7F}, 20_000)
	addr := startDiverting(t, func(_ context.Context, r *http.Request) (*http.Response, bool) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"image/jpeg"}, "Cache-Control": {"max-age=259200"}},
			Body:       io.NopCloser(bytes.NewReader(image)),
		}, true
	})
	resp, body := roundTrip(t, addr, "GET /photo/:/transcode?width=360&height=360&minSize=1&format=jpeg&url=%2Flibrary%2Fmetadata%2F7%2Fthumb%2F5 HTTP/1.1\r\nHost: plex\r\nX-Plex-Token: t\r\n\r\n")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "image/jpeg", resp.Header.Get("Content-Type"))
	require.Equal(t, "max-age=259200", resp.Header.Get("Cache-Control"))
	require.Equal(t, "1.0", resp.Header.Get("X-Plex-Protocol"))
	require.EqualValues(t, len(image), resp.ContentLength)
	require.Equal(t, string(image), body)
}

// A search of the library is offered, and the older hub search with it
// (pkg/plex/search: the titles of Plex's cloud catalogue the library
// lacks); one the divert declines reaches Plex as it came. The guide's own
// search, under its provider's path, is not offered.
func TestASearchOfTheLibraryIsOfferedAndTheGuidesIsNot(t *testing.T) {
	var seen []string
	addr := startDiverting(t, func(_ context.Context, r *http.Request) (*http.Response, bool) {
		seen = append(seen, r.Method+" "+r.URL.Path+" query="+r.URL.Query().Get("query"))
		return nil, false
	})
	const uri = "/library/search?query=dune&limit=100&searchTypes=movies%2Cmusic%2Cpeople%2Ctv&includeCollections=1&includeExternalMedia=1&X-Plex-Token=t"
	_, body := roundTrip(t, addr, "GET "+uri+" HTTP/1.1\r\nHost: plex\r\nAccept: application/json\r\n\r\n")
	require.Equal(t, "upstream GET "+uri, body)
	_, body = roundTrip(t, addr, "GET /hubs/search?query=dune HTTP/1.1\r\nHost: plex\r\n\r\n")
	require.Equal(t, "upstream GET /hubs/search?query=dune", body)
	require.Equal(t, []string{"GET /library/search query=dune", "GET /hubs/search query=dune"}, seen)

	for _, line := range []string{
		"GET /tv.plex.providers.epg.xmltv:130/library/search?query=dune",
		"GET /library/searches?query=dune",
		"GET /hubs/search/voice?query=dune",
		"POST /library/search?query=dune",
	} {
		_, body = roundTrip(t, addr, line+" HTTP/1.1\r\nHost: plex\r\nContent-Length: 0\r\n\r\n")
		require.Equal(t, "upstream "+line, body)
	}
	require.Len(t, seen, 2, "only the two searches are offered")
}

// A request that names a title of Plex's cloud catalogue is offered, whatever
// its method and wherever the id is: in the path, or in a parameter as
// written or encoded. An item of Plex's own, whose id is a number, is not,
// nor a run of hex digits that is longer or is no id of its own.
func TestARequestThatNamesACloudTitleIsOffered(t *testing.T) {
	var seen []string
	addr := startDiverting(t, func(_ context.Context, r *http.Request) (*http.Response, bool) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		return nil, false
	})
	const id = "5d7768273c3c2a001fbcb51a"
	offered := []string{
		"GET /library/metadata/" + id,
		"GET /library/metadata/" + id + "?includeExtras=1&excludeElements=Media",
		"GET /library/metadata/" + id + "/children",
		"GET /hubs/metadata/" + id + "/related",
		"GET /:/scrobble?identifier=com.plexapp.plugins.library&key=" + id,
		"PUT /:/rate?key=" + id + "&rating=10",
		"GET /video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F" + id + "&directPlay=1",
		"POST /playQueues?type=video&uri=server%3A%2F%2Fmach%2Fcom.plexapp.plugins.library%2Flibrary%2Fmetadata%2F" + id + "%2Fchildren",
	}
	for _, line := range offered {
		_, body := roundTrip(t, addr, line+" HTTP/1.1\r\nHost: plex\r\nContent-Length: 0\r\n\r\n")
		require.Equal(t, "upstream "+line, body, "a request the divert declines goes on to Plex as it came")
	}
	require.Equal(t, offered, seen)

	for _, line := range []string{
		"GET /library/metadata/12345",
		"GET /library/metadata/12345/children",
		"GET /:/scrobble?identifier=com.plexapp.plugins.library&key=12345",
		"GET /library/metadata/" + id + "0123",
		"GET /library/metadata/12345/thumb/" + id + "abcdef0123456789",
		"GET /library/parts/1/file.mkv?name=x" + id,
		"GET /library/metadata/" + strings.ToUpper(id),
	} {
		_, body := roundTrip(t, addr, line+" HTTP/1.1\r\nHost: plex\r\nContent-Length: 0\r\n\r\n")
		require.Equal(t, "upstream "+line, body)
	}
	require.Len(t, seen, len(offered), "nothing else is offered")
}
