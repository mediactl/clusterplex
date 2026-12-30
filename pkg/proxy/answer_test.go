package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const searchRequest = "GET /library/search?query=dune&searchTypes=movies HTTP/1.1\r\nHost: plex\r\nAccept: application/json\r\n\r\n"

// startAnswering is a proxy whose divert answers every search of the library
// with body, and ends a client's TLS with cert when it is given one.
func startAnswering(t *testing.T, cert *tls.Certificate, body string) (*TCP, net.Addr) {
	t.Helper()
	p := &TCP{
		Listen: "127.0.0.1:0", Target: httpUpstream(t), Logger: slog.New(slog.DiscardHandler),
		Divert: func(_ context.Context, req *http.Request) (*http.Response, bool) {
			if req.URL.Path != "/library/search" {
				return nil, false
			}
			return &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-cache"}},
				Body: io.NopCloser(strings.NewReader(body)),
			}, true
		},
	}
	if cert != nil {
		p.Terminate = func(string) *tls.Certificate { return cert }
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	addr, err := p.Start(ctx)
	require.NoError(t, err)
	return p, addr
}

// recorded keeps everything its peer sent, as it came off the connection.
type recorded struct {
	net.Conn
	got bytes.Buffer
}

func (c *recorded) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.got.Write(b[:n])
	return n, err
}

// alertRecord is the content type of a TLS alert record. TLS 1.2 writes it
// in the clear on each record's head; TLS 1.3 hides it.
const alertRecord = 21

// dialTLS12 is a TLS 1.2 client of addr over a connection that records what
// the proxy sends: crypto/tls reads a connection that ended with no
// close_notify as ended all the same (it takes an EOF on a record boundary
// for the end, as browsers do), so whether one came is read off the wire.
func dialTLS12(t *testing.T, addr net.Addr) (*tls.Conn, *recorded) {
	t.Helper()
	raw, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	rec := &recorded{Conn: raw}
	conn := tls.Client(rec, &tls.Config{ServerName: "a.b.plex.direct", InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12})
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, conn.Handshake())
	return conn, rec
}

// lastRecord is the content type of the last TLS record in stream.
func lastRecord(t *testing.T, stream []byte) byte {
	t.Helper()
	var last byte
	for len(stream) > 0 {
		require.GreaterOrEqual(t, len(stream), 5, "a record's head")
		n := 5 + (int(stream[3])<<8 | int(stream[4]))
		require.GreaterOrEqual(t, len(stream), n, "a whole record")
		last, stream = stream[0], stream[n:]
	}
	return last
}

// An answer the proxy wrote itself, on a TLS connection it ended, finishes
// as TLS has a peer finish: with a close_notify before the connection goes.
// Without one a client cannot tell the whole answer from one cut short, and
// Apple's does not take it: a managed account's search on an iPhone on the
// LAN showed nothing of an answer Plex Web took (talos, 2026-12-30), while
// Plex's own answers, which the pipe ends with one, were shown.
func TestAnAnswerOnTerminatedTLSEndsWithCloseNotify(t *testing.T) {
	body := strings.Repeat("x", 40<<10)
	_, addr := startAnswering(t, testCert(t, "a.b.plex.direct"), body)
	conn, rec := dialTLS12(t, addr)
	_, err := io.WriteString(conn, searchRequest)
	require.NoError(t, err)
	got, err := io.ReadAll(conn)
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(string(got), body), "the whole answer")
	require.EqualValues(t, alertRecord, lastRecord(t, rec.got.Bytes()), "the last thing sent is the close_notify")
}

// What a client sends once it has the answer is read, not met with a reset:
// a TLS client sends its own close_notify then, and a reset on a connection
// with the answer still unread in it loses the answer on a stack that drops
// what it holds when one comes. The proxy says it has no more to send and
// waits for the client to end the connection; it lets go as soon as it has.
func TestAnAnsweredClientThatStillSendsIsNotReset(t *testing.T) {
	p, addr := startAnswering(t, nil, "found")
	conn, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = io.WriteString(conn, searchRequest)
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	got, err := io.ReadAll(conn)
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(string(got), "found"), "the answer, then the proxy's end of the connection")

	_, err = conn.Write([]byte("x"))
	require.NoError(t, err)
	time.Sleep(100 * time.Millisecond)
	// A reset that answered the first byte fails the next write.
	_, err = conn.Write([]byte("y"))
	require.NoError(t, err, "what the client sent after the answer was met with a reset")

	require.NoError(t, conn.Close())
	require.Eventually(t, func() bool { return p.Open() == 0 }, time.Second, 10*time.Millisecond,
		"the proxy lets go once the client has closed, well within the wait it allows")
}

// A client that never ends the connection is waited for only so long.
func TestAnAnsweredClientThatNeverClosesIsLetGoOf(t *testing.T) {
	was := lingerWait
	lingerWait = 150 * time.Millisecond
	t.Cleanup(func() { lingerWait = was })
	p, addr := startAnswering(t, nil, "found")
	conn, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = io.WriteString(conn, searchRequest)
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	got, err := io.ReadAll(conn)
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(string(got), "found"))
	require.Equal(t, 1, p.Open(), "held while the client may still end it")
	require.Eventually(t, func() bool { return p.Open() == 0 }, 2*time.Second, 10*time.Millisecond)
}

// writesConn records each write made to it.
type writesConn struct {
	net.Conn
	writes [][]byte
}

func (c *writesConn) Write(b []byte) (int, error) {
	c.writes = append(c.writes, bytes.Clone(b))
	return len(b), nil
}

// The answer is written whole. http.Response.Write hands its writer the
// status line, then each header's name, separator, value and line end, and a
// TLS connection makes a record and a packet of each: 32 of them ahead of
// one search's body (talos, 2026-12-30).
func TestAnAnswerIsWrittenInOnePiece(t *testing.T) {
	conn := &writesConn{}
	(&TCP{}).answer(context.Background(), conn, &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-cache"}, "Vary": {"Accept-Encoding"}},
		Body:       io.NopCloser(strings.NewReader("found")),
	})
	require.Len(t, conn.writes, 1)
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(conn.writes[0])), nil)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "found", string(body))
	require.True(t, resp.Close, "Connection: close, as before")
}

// A TLS connection the proxy ended and then has nothing to say on -- Plex is
// not there to take its request -- still finishes with a close_notify: the
// TLS connection is closed before the TCP connection under it.
func TestATerminatedConnectionThePipeNeverOpenedEndsWithCloseNotify(t *testing.T) {
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	target := gone.Addr().String()
	require.NoError(t, gone.Close())
	cert := testCert(t, "a.b.plex.direct")
	p := &TCP{
		Listen: "127.0.0.1:0", Target: target, Logger: slog.New(slog.DiscardHandler), DialTimeout: time.Second,
		Terminate: func(string) *tls.Certificate { return cert },
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	addr, err := p.Start(ctx)
	require.NoError(t, err)
	conn, rec := dialTLS12(t, addr)
	_, err = io.WriteString(conn, "GET /identity HTTP/1.1\r\nHost: plex\r\n\r\n")
	require.NoError(t, err)
	got, err := io.ReadAll(conn)
	require.NoError(t, err)
	require.Empty(t, got)
	require.EqualValues(t, alertRecord, lastRecord(t, rec.got.Bytes()), "the last thing sent is the close_notify")
}
