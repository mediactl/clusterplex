package plexposters

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// What the server did with a request to the photo transcoder: the
// answers counter's result label. Every one but served leaves the request
// to Plex.
const (
	answerServed    = "served"
	answerNotPoster = "not-poster" // the image is not an item's poster
	answerParams    = "params"     // a parameter the server does not know
	answerFormat    = "format"     // a format other than JPEG
	answerSize      = "size"       // no box, or a minSize or upscale the server does not know
	answerLarge     = "large"      // not small by any rule
	answerRow       = "row"        // the row is not showing a poster Plex downloaded
	answerUnpaired  = "unpaired"   // that poster has no compact twin
	answerNoToken   = "no-token"   // the client sent no token
	answerDenied    = "denied"     // Plex would not show this client the item
	answerBytes     = "bytes"      // the twin could not be had
	answerTime      = "time"       // the budget ran out
	answerPanic     = "panic"      // the server itself failed; logged
)

// defaultBudget is how long a request may wait for its compact poster. It
// is generous on purpose: a request declined for time is the regular
// poster, which a phone then keeps for three days beside its compact
// neighbours. A cold grid of seventy posters is made four at a time at
// tens of milliseconds each, so the last of them waits a second or two;
// Plex's own transcoder keeps a client waiting as long on a cold grid.
const defaultBudget = 5 * time.Second

// plexCacheControl is what Plex's photo transcoder says of its answers
// (talos, PMS 1.43.5, 2026-11-28): three days, and no validator.
const plexCacheControl = "max-age=259200"

// Row is what a row says of its poster: its user_thumb_url and its library
// section. An empty thumb is a row that is not there.
type Row func(ctx context.Context, id int64) (thumb string, section int64, err error)

// Server answers a small poster request with clustarr's compact rendition
// (clustarr's compact-posters design, §5.4), scaled and headed as Plex
// answers the same request, and leaves every request it has any doubt
// about to Plex.
type Server struct {
	// Observer, when set, is still offered every request, so what clients
	// ask for stays counted.
	Observer *Observer
	// Rules say which requests are small.
	Rules []Rule
	Row   Row
	Pairs *Pairs
	// Access asks Plex whether the client may see the item.
	Access  *Access
	Twins   *Twins
	Metrics *Metrics
	Logger  *slog.Logger
	// Budget bounds the whole answer; 0 is 5 s.
	Budget time.Duration
}

// Divert is the proxy's Divert.
func (s *Server) Divert(ctx context.Context, req *http.Request) (*http.Response, bool) {
	if s.Observer != nil {
		s.Observer.Divert(ctx, req)
	}
	r, ok := Parse(req)
	if !ok {
		return nil, false
	}
	body, answer := s.guarded(ctx, req, r)
	s.Metrics.answered(answer)
	if answer != answerServed {
		return nil, false
	}
	return &http.Response{
		Status:     "200 OK",
		StatusCode: http.StatusOK,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header: http.Header{
			"X-Plex-Protocol": {"1.0"},
			"Content-Type":    {"image/jpeg"},
			"Content-Length":  {strconv.Itoa(len(body))},
			"Cache-Control":   {plexCacheControl},
		},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}, true
}

// guarded is answer with a panic turned into a request left to Plex: the
// proxy recovers nothing, and the manager's death is Plex's.
func (s *Server) guarded(ctx context.Context, req *http.Request, r Request) (body []byte, answer string) {
	defer func() {
		if p := recover(); p != nil {
			body, answer = nil, answerPanic
			if s.Logger != nil {
				s.Logger.Error("compact posters: answering a poster request panicked; the request is left to Plex", "panic", fmt.Sprint(p))
			}
		}
	}()
	return s.answer(ctx, req, r)
}

// answer is the compact poster for r, or why there is none.
func (s *Server) answer(ctx context.Context, req *http.Request, r Request) ([]byte, string) {
	switch {
	case r.Target != TargetPoster:
		return nil, answerNotPoster
	case !r.Understood:
		return nil, answerParams
	case r.Format != "" && r.Format != "jpeg":
		return nil, answerFormat
	case r.Width <= 0 || r.Height <= 0 || !oneOf(r.Upscale, "", "0", "1") || !oneOf(r.MinSize, "", "0", "1"):
		return nil, answerSize
	case !Small(r, s.Rules):
		return nil, answerLarge
	}
	budget := s.Budget
	if budget <= 0 {
		budget = defaultBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	// out is why a step failed: the budget when that is what ran out.
	out := func(why string) string {
		if ctx.Err() != nil {
			return answerTime
		}
		return why
	}

	thumb, section, err := s.Row(ctx, r.Item)
	if err != nil || !strings.HasPrefix(thumb, downloadedPoster) {
		return nil, out(answerRow)
	}
	// metadata://posters/<agent>_<SHA-1 of the URL it was downloaded from>
	i := strings.LastIndexByte(thumb, '_')
	if i < 0 {
		return nil, answerRow
	}
	path, ok := s.Pairs.Compact(thumb[i+1:])
	if !ok {
		return nil, answerUnpaired
	}
	if tokenOf(req) == "" {
		return nil, answerNoToken
	}
	if !s.Access.Allowed(ctx, req, section, r.Item) {
		return nil, out(answerDenied)
	}
	body, ok := s.Twins.Answer(ctx, path, r.Width, r.Height, r.Cover())
	if !ok {
		return nil, out(answerBytes)
	}
	return body, answerServed
}

func oneOf(s string, values ...string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}
