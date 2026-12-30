// Package search adds the titles of Plex's cloud catalogue that the library
// lacks to the server's own search answer.
//
// A Plex app asks three places when its user searches: the server's library
// (/library/search), the server's Live TV guide, and Plex's cloud catalogue
// (discover.provider.plex.tv/library/search, "More Ways to Watch"). It asks
// the third only when the cloud's /settings/searchProviders lists "discover"
// for the account, and Plex lists it for no managed account of a Plex Home
// (captured in Plex Web 4.163.0 on the owner's Home, 2026-12-29: with that one
// answer swapped for the owner's, a managed member's app asked the cloud and
// the cloud answered it). So a managed member's search finds nothing the
// library lacks, and has nothing to put on a Watchlist. That answer is Plex's
// own host's: no proxy of ours is on its way.
//
// The server's answer is on the proxy's way, and the cloud's search answers
// anyone, with no token. So the divert asks the cloud the same question and
// adds the titles the caller's library does not hold to the server's answer,
// each exactly as the cloud wrote it. A title's source names the Discover
// provider, which plex.tv gives every account's app, so the app opens Plex's
// own page for it, Add to Watchlist and all, and merges a title it also got
// from the cloud itself (the same capture, on the owner's profile).
//
// Nothing of the caller goes to the cloud but the words searched for and the
// language asked in: no token and no client identifier.
//
// Who gains the titles is a Rule: the managed accounts of the owner's Plex
// Home alone unless it says otherwise (owner, 2026-12-30: "Only managed
// accounts"), told by the token a search carries (pkg/plex/accounts), and
// of those not one under a restriction profile unless the rule says so.
package search

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
)

const (
	// DefaultCloud is Plex's cloud catalogue, the Discover provider.
	DefaultCloud = "https://discover.provider.plex.tv"

	// libraryPath is the library's search, which the titles are added to;
	// hubsPath is the older search some apps may still ask, only counted.
	libraryPath = "/library/search"
	hubsPath    = "/hubs/search"

	// cloudLimit is how many titles the cloud is asked for, and so the most
	// one search gains.
	cloudLimit = 10
	// cloudTimeout is how long the cloud may take: a search is answered
	// without it rather than later. It answers in a tenth of a second or
	// three (measured 2026-12-30), and a search waits for it.
	cloudTimeout = 2 * time.Second
	// cloudDial is how long one of the cloud's addresses may take to
	// connect, so that a second one is still tried within cloudTimeout.
	cloudDial   = time.Second
	plexTimeout = 30 * time.Second
	// After downAfter failures in a row the cloud is taken to be down, and
	// for downFor searches are answered at once without it: no search
	// waits cloudTimeout for a cloud that is not there.
	downAfter = 3
	downFor   = 30 * time.Second
	// maxBody caps what is read of one answer of Plex's, cloudBody of the
	// cloud's (ten titles with their artwork are some 20 KiB).
	maxBody   = 8 << 20
	cloudBody = 2 << 20
	// cacheFor is how long the cloud's answer to one question is kept: an
	// app asks the same words again when its user opens the full results.
	cacheFor  = time.Minute
	cacheSize = 256
	// external is the cloud answer's group of titles, "More Ways To Watch".
	external = "external"
	// heldPage is the most rows asked of Plex for the titles it may hold:
	// a title can be held more than once (two libraries, two editions).
	heldPage = 200
)

// What became of a search, the metric's result label.
const (
	// ResultObserved: the search was only counted, and Plex answered it.
	ResultObserved = "observed"
	// ResultAdded: the answer carries titles of the cloud's.
	ResultAdded = "added"
	// ResultNone: the cloud had no title the library lacks.
	ResultNone = "none"
	// ResultOwner: the search is the owner's: it carried the server's own
	// token, or one of the owner's devices'. Their app asks the cloud
	// itself.
	ResultOwner = "owner"
	// ResultNotManaged: the search is an account's that is not a managed
	// one of the owner's Plex Home: a friend's, whose app asks the cloud
	// itself.
	ResultNotManaged = "not_managed"
	// ResultRestrictionProfile: the search is a managed account's that is
	// under a restriction profile, and those are left out.
	ResultRestrictionProfile = "restriction_profile"
	// ResultUnknown: whose the search's token is is not known (plex.tv's
	// list does not name it, or has not been read), so it gains nothing.
	ResultUnknown = "unknown"
	// ResultNotTitles: the search names no words, or asks for neither
	// movies nor shows.
	ResultNotTitles = "not_titles"
	// ResultPaged: the search asks for a page of the answer.
	ResultPaged = "paged"
	// ResultNotJSON: the search asks for XML, which the cloud does not
	// write its titles in.
	ResultNotJSON = "not_json"
	// ResultPlexFailed: Plex did not answer the search asked on the
	// caller's behalf; the caller's own request went on to it.
	ResultPlexFailed = "plex_failed"
	// ResultCloudFailed: the cloud did not answer in time.
	ResultCloudFailed = "cloud_failed"
	// ResultCheckFailed: Plex did not say which of the cloud's titles the
	// library holds, so none was added.
	ResultCheckFailed = "check_failed"
)

var (
	errNoLogger     = errors.New("search: Logger is required")
	errCloudRequest = errors.New("the request could not be made")
	errCloudAnswer  = errors.New("the cloud's answer is no use")
	errCloudDown    = errors.New("the cloud failed several searches in a row and is not asked for now")
)

// Config is what a Search is made from.
type Config struct {
	// Plex is Plex, host:port.
	Plex string
	// Cloud is the cloud catalogue's base URL; DefaultCloud when empty.
	Cloud string
	// Rule is who the cloud's titles are added for, read at each search,
	// so it can follow a config file. Nil adds them for no one: a search
	// is only counted, and every one goes to Plex as it came.
	Rule func() Rule
	// Who is whose a token is (pkg/plex/accounts); false when it is not
	// known. Nil knows no one.
	Who func(token string) (plexaccounts.Account, bool)
	// Owner is the server's own plex.tv token, read at each search; a
	// search that carries it is the owner's whatever Who says. Nil, or an
	// empty answer, tells no search by it.
	Owner func() string
	// PlexClient asks Plex and CloudClient the cloud; nil is a client of
	// this package's own.
	PlexClient, CloudClient *http.Client
	// Metrics counts the searches; nil counts none.
	Metrics *Metrics
	// Logger is required. No line of it holds the words searched for, a
	// token or a title.
	Logger *slog.Logger
}

// Rule says who a search gains the cloud's titles for.
type Rule struct {
	// Add has the titles added at all; without it searches are only
	// counted.
	Add bool
	// Everyone has them added for every account but the owner's, known or
	// not. Without it they are added for the managed accounts of the
	// owner's Plex Home alone, which are the ones Plex gives no cloud
	// search, and an account that is not known gets none.
	Everyone bool
	// RestrictionProfiles has them added for a managed account under a
	// restriction profile too (Younger Kid, Older Kid, Teen). The cloud's
	// titles carry no content rating to hold one back by, so such an
	// account is shown everything the words match.
	RestrictionProfiles bool
}

// Search is the proxy's part in a search of the library.
type Search struct {
	cfg Config

	mu    sync.Mutex
	cache map[string]cached
	// failed counts the cloud's failures in a row; until downUntil it is
	// not asked.
	failed    int
	downUntil time.Time
	now       func() time.Time
}

// title is one of the cloud's, as it wrote it.
type title struct {
	guid string
	raw  json.RawMessage
}

type cached struct {
	at     time.Time
	titles []title
}

// New is a Search of c.
func New(c Config) (*Search, error) {
	if c.Logger == nil {
		return nil, errNoLogger
	}
	if c.Cloud == "" {
		c.Cloud = DefaultCloud
	}
	c.Cloud = strings.TrimRight(c.Cloud, "/")
	if c.PlexClient == nil {
		// Plex is in this pod, across the link the proxy owns: a request
		// made for a TLS client goes to it over TLS, its certificate not
		// verified again (pkg/plexhubs does the same).
		c.PlexClient = &http.Client{Timeout: plexTimeout, Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the pod's own Plex
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
			// Across a link inside the pod a compressed body saves
			// nothing, and Plex then describes that body in headers.
			DisableCompression: true,
		}}
	}
	if c.CloudClient == nil {
		// A transport of its own: its connections are closed when the
		// cloud fails, and the manager's other clients keep theirs.
		c.CloudClient = &http.Client{Timeout: cloudTimeout, Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: cloudDial}).DialContext,
			TLSHandshakeTimeout: cloudDial,
			ForceAttemptHTTP2:   true,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     time.Minute,
		}}
	}
	return &Search{cfg: c, cache: map[string]cached{}, now: time.Now}, nil
}

// Divert is the proxy's Divert for a search. It claims a search of the
// library that it asked Plex on the caller's behalf, and answers with what
// Plex said and the cloud's titles the library lacks; any other request,
// and any search it has a doubt about before asking Plex, goes on to Plex
// as it came.
func (s *Search) Divert(ctx context.Context, req *http.Request) (*http.Response, bool) {
	if req.Method != http.MethodGet || (req.URL.Path != libraryPath && req.URL.Path != hubsPath) {
		return nil, false
	}
	q := req.URL.Query()
	who := caller{
		platform: param(req, q, "X-Plex-Platform"),
		product:  param(req, q, "X-Plex-Product"),
		route:    "library",
	}
	if req.URL.Path == hubsPath {
		who.route = "hubs"
	}
	var rule Rule
	if s.cfg.Rule != nil {
		rule = s.cfg.Rule()
	}
	if !rule.Add || req.URL.Path == hubsPath {
		s.done(ctx, who, ResultObserved, 0)
		return nil, false
	}
	words := strings.TrimSpace(q.Get("query"))
	types := titleTypes(q.Get("searchTypes"))
	switch {
	case words == "" || types == "":
		s.done(ctx, who, ResultNotTitles, 0)
		return nil, false
	case param(req, q, "X-Plex-Container-Start") != "" || param(req, q, "X-Plex-Container-Size") != "":
		s.done(ctx, who, ResultPaged, 0)
		return nil, false
	case !strings.Contains(req.Header.Get("Accept"), "json"):
		s.done(ctx, who, ResultNotJSON, 0)
		return nil, false
	}
	if left := s.leftOut(param(req, q, "X-Plex-Token"), rule); left != "" {
		s.done(ctx, who, left, 0)
		return nil, false
	}

	// The cloud is asked while Plex is.
	found := make(chan []title, 1)
	go func() {
		titles, err := s.cloud(ctx, words, types, param(req, q, "X-Plex-Language"))
		if err != nil {
			s.cfg.Logger.DebugContext(ctx, "the cloud catalogue did not answer a search", "err", err)
		}
		found <- titles
	}()
	body, header, ok := s.plex(ctx, req, req.URL.RequestURI())
	if !ok {
		s.done(ctx, who, ResultPlexFailed, 0)
		return nil, false
	}
	if !strings.Contains(header.Get("Content-Type"), "json") {
		s.done(ctx, who, ResultNotJSON, 0)
		return answer(req, header, body), true
	}
	titles := <-found
	if titles == nil {
		s.done(ctx, who, ResultCloudFailed, 0)
		return answer(req, header, body), true
	}
	out, added, result := s.add(ctx, req, q, body, titles)
	s.done(ctx, who, result, added)
	return answer(req, header, out), true
}

// caller is what a search says of the app that asked, for the count and
// the log: never who.
type caller struct{ platform, product, route string }

func (s *Search) done(ctx context.Context, who caller, result string, added int) {
	s.cfg.Metrics.count(who, result, added)
	s.cfg.Logger.DebugContext(ctx, "a search", "route", who.route, "platform", who.platform, "product", who.product, "result", result, "added", added)
}

// param is a parameter a Plex app sends as a header or in the query (a
// browser app sends its token and client parameters in the query).
func param(req *http.Request, q url.Values, name string) string {
	if v := req.Header.Get(name); v != "" {
		return v
	}
	return q.Get(name)
}

// titleTypes is the cloud's searchTypes for a search of the library's:
// movies and tv, as far as the search asks for them. Empty when it asks for
// neither.
func titleTypes(searchTypes string) string {
	var out []string
	for _, t := range strings.Split(searchTypes, ",") {
		if t = strings.TrimSpace(t); (t == "movies" || t == "tv") && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

// leftOut is why the search that carries token gains nothing under rule,
// as a result; empty when it gains the cloud's titles.
func (s *Search) leftOut(token string, rule Rule) string {
	if s.cfg.Owner != nil && token != "" {
		if own := s.cfg.Owner(); own != "" && subtle.ConstantTimeCompare([]byte(token), []byte(own)) == 1 {
			return ResultOwner
		}
	}
	var (
		account plexaccounts.Account
		known   bool
	)
	if s.cfg.Who != nil {
		account, known = s.cfg.Who(token)
	}
	switch {
	case known && account.Owner:
		return ResultOwner
	case rule.Everyone:
		return ""
	case !known:
		return ResultUnknown
	case !account.Managed:
		return ResultNotManaged
	case account.Profile != "" && !rule.RestrictionProfiles:
		return ResultRestrictionProfile
	}
	return ""
}

// plex asks Plex uri as the caller of from asked it: its headers, its host,
// and TLS when its connection was. The body is read whole and answered
// whole, so nothing conditional, ranged or encoded is asked.
func (s *Search) plex(ctx context.Context, from *http.Request, uri string) ([]byte, http.Header, bool) {
	scheme := "http://"
	if from.TLS != nil {
		scheme = "https://"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+s.cfg.Plex+uri, nil)
	if err != nil {
		return nil, nil, false
	}
	for name, values := range from.Header {
		switch http.CanonicalHeaderKey(name) {
		case "Connection", "Accept-Encoding", "Content-Length", "Range", "If-Range", "If-None-Match", "If-Modified-Since":
			continue
		}
		req.Header[name] = values
	}
	req.Host = from.Host
	resp, err := s.cfg.PlexClient.Do(req)
	if err != nil {
		return nil, nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(body) > maxBody {
		return nil, nil, false
	}
	return body, resp.Header, true
}

// cloud is the cloud's titles for words: nil and why when it did not answer,
// empty when it knows none. Nothing of the caller goes with the question,
// and the error names neither the words nor the address asked.
func (s *Search) cloud(ctx context.Context, words, types, language string) ([]title, error) {
	key := language + "\x00" + types + "\x00" + strings.ToLower(words)
	s.mu.Lock()
	if c, ok := s.cache[key]; ok && s.now().Sub(c.at) < cacheFor {
		s.mu.Unlock()
		return c.titles, nil
	}
	down := s.now().Before(s.downUntil)
	s.mu.Unlock()
	if down {
		return nil, errCloudDown
	}
	titles, err := s.askCloud(ctx, words, types, language)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if s.failed++; s.failed >= downAfter {
			s.failed, s.downUntil = 0, s.now().Add(downFor)
		}
		// A connection the failure was on is not asked again.
		s.cfg.CloudClient.CloseIdleConnections()
		return nil, err
	}
	s.failed = 0
	if len(s.cache) >= cacheSize {
		clear(s.cache)
	}
	s.cache[key] = cached{at: s.now(), titles: titles}
	return titles, nil
}

// askCloud asks the cloud itself.
func (s *Search) askCloud(ctx context.Context, words, types, language string) ([]title, error) {
	ctx, cancel := context.WithTimeout(ctx, cloudTimeout)
	defer cancel()
	ask := url.Values{
		"query":           {words},
		"limit":           {strconv.Itoa(cloudLimit)},
		"searchTypes":     {types},
		"searchProviders": {"discover"},
		"includeMetadata": {"1"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.Cloud+libraryPath+"?"+ask.Encode(), nil)
	if err != nil {
		return nil, errCloudRequest
	}
	req.Header.Set("Accept", "application/json")
	if language != "" {
		req.Header.Set("X-Plex-Language", language)
	}
	resp, err := s.cfg.CloudClient.Do(req)
	if err != nil {
		// The client's error carries the address asked, words and all.
		var asked *url.Error
		if errors.As(err, &asked) {
			err = asked.Err
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, cloudBody+1))
	switch {
	case err != nil:
		return nil, err
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", errCloudAnswer, resp.StatusCode)
	case len(body) > cloudBody:
		return nil, fmt.Errorf("%w: longer than %d bytes", errCloudAnswer, cloudBody)
	}
	titles, ok := cloudTitles(body)
	if !ok {
		return nil, fmt.Errorf("%w: not a search answer", errCloudAnswer)
	}
	return titles, nil
}

// result is one search result's metadata, as far as this package reads it.
type result struct {
	Metadata struct {
		GUID string `json:"guid"`
		Type string `json:"type"`
	} `json:"Metadata"`
}

// cloudTitles is the movies and shows of the cloud's answer, each as
// written; false when the body is not a search answer.
func cloudTitles(body []byte) ([]title, bool) {
	var doc struct {
		MediaContainer *struct {
			SearchResults []struct {
				ID           string            `json:"id"`
				SearchResult []json.RawMessage `json:"SearchResult"`
			} `json:"SearchResults"`
		} `json:"MediaContainer"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.MediaContainer == nil {
		return nil, false
	}
	titles := []title{}
	for _, group := range doc.MediaContainer.SearchResults {
		if group.ID != external {
			continue
		}
		for _, raw := range group.SearchResult {
			var r result
			if json.Unmarshal(raw, &r) != nil || !strings.HasPrefix(r.Metadata.GUID, "plex://") {
				continue
			}
			if r.Metadata.Type != "movie" && r.Metadata.Type != "show" {
				continue
			}
			if !slices.ContainsFunc(titles, func(t title) bool { return t.guid == r.Metadata.GUID }) {
				titles = append(titles, title{guid: r.Metadata.GUID, raw: raw})
			}
		}
	}
	return titles, true
}

// add is Plex's answer with the titles the caller's library lacks added:
// the answer, how many it gained, and what became of the search. An answer
// it cannot read, and a library it cannot ask, leave the answer as Plex
// wrote it.
func (s *Search) add(ctx context.Context, req *http.Request, q url.Values, body []byte, titles []title) ([]byte, int, string) {
	var doc, mc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil || json.Unmarshal(doc["MediaContainer"], &mc) != nil {
		return body, 0, ResultNotJSON
	}
	var results []json.RawMessage
	if raw, ok := mc["SearchResult"]; ok && json.Unmarshal(raw, &results) != nil {
		return body, 0, ResultNotJSON
	}
	answered := map[string]bool{}
	for _, raw := range results {
		var r result
		if json.Unmarshal(raw, &r) == nil && r.Metadata.GUID != "" {
			answered[r.Metadata.GUID] = true
		}
	}
	var lacking []title
	for _, t := range titles {
		if !answered[t.guid] {
			lacking = append(lacking, t)
		}
	}
	if len(lacking) == 0 {
		return body, 0, ResultNone
	}
	// A title the answer does not list can still be in the library: the
	// search ranks by its own measure, and stops at its limit.
	held, ok := s.held(ctx, req, q, lacking)
	if !ok {
		return body, 0, ResultCheckFailed
	}
	added := 0
	for _, t := range lacking {
		if !held[t.guid] {
			results = append(results, t.raw)
			added++
		}
	}
	if added == 0 {
		return body, 0, ResultNone
	}
	var err error
	if mc["SearchResult"], err = marshal(results); err != nil {
		return body, 0, ResultNotJSON
	}
	if mc["size"], err = marshal(len(results)); err != nil {
		return body, 0, ResultNotJSON
	}
	if doc["MediaContainer"], err = marshal(mc); err != nil {
		return body, 0, ResultNotJSON
	}
	out, err := marshal(doc)
	if err != nil {
		return body, 0, ResultNotJSON
	}
	return out, added, ResultAdded
}

// marshal is v as JSON with what Plex and the cloud wrote left as written:
// encoding/json would otherwise write the & of every artwork URL as an
// escape.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// held is which of titles the caller's library holds, asked of Plex as the
// caller: /library/all?guid= takes several, as a Plex app asks it for one
// when it opens a cloud title's page. The caller's token and client
// parameters go with it, as they came.
func (s *Search) held(ctx context.Context, req *http.Request, q url.Values, titles []title) (map[string]bool, bool) {
	guids := make([]string, len(titles))
	for i, t := range titles {
		guids[i] = t.guid
	}
	ask := url.Values{
		"guid":                   {strings.Join(guids, ",")},
		"excludeElements":        {"Media,Genre,Country,Director,Writer,Role,Collection,Image,UltraBlurColors"},
		"excludeFields":          {"summary,tagline"},
		"X-Plex-Container-Start": {"0"},
		"X-Plex-Container-Size":  {strconv.Itoa(heldPage)},
	}
	for name, values := range q {
		if strings.HasPrefix(name, "X-Plex-") && ask.Get(name) == "" {
			ask[name] = values
		}
	}
	body, header, ok := s.plex(ctx, req, "/library/all?"+ask.Encode())
	if !ok || !strings.Contains(header.Get("Content-Type"), "json") {
		return nil, false
	}
	var doc struct {
		MediaContainer *struct {
			Metadata []struct {
				GUID string `json:"guid"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.MediaContainer == nil {
		return nil, false
	}
	held := map[string]bool{}
	for _, row := range doc.MediaContainer.Metadata {
		held[row.GUID] = true
	}
	return held, true
}

// gzipFrom is the body size from which an answer is compressed for a client
// that accepts it, as PMS compresses its own.
const gzipFrom = 1 << 10

// answer is body sent as Plex's answer: under Plex's own headers, which a
// browser app needs (the Access-Control-* ones Plex gave its Origin), but
// those that describe the body Plex sent.
func answer(req *http.Request, header http.Header, body []byte) *http.Response {
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}}
	for name, values := range header {
		switch http.CanonicalHeaderKey(name) {
		case "Content-Length", "Content-Encoding", "Transfer-Encoding", "Connection", "Keep-Alive", "Etag", "Last-Modified", "Accept-Ranges", "Content-Range",
			"X-Plex-Content-Compressed-Length", "X-Plex-Content-Original-Length":
			continue
		}
		resp.Header[name] = values
	}
	if acceptsGzip(req) && len(body) >= gzipFrom {
		var packed bytes.Buffer
		zw := gzip.NewWriter(&packed)
		if _, err := zw.Write(body); err == nil && zw.Close() == nil {
			body = packed.Bytes()
			resp.Header.Set("Content-Encoding", "gzip")
			resp.Header.Add("Vary", "Accept-Encoding")
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp
}

// acceptsGzip reports whether the client's Accept-Encoding names gzip.
func acceptsGzip(req *http.Request) bool {
	for _, v := range req.Header.Values("Accept-Encoding") {
		for _, enc := range strings.Split(v, ",") {
			name, _, _ := strings.Cut(strings.TrimSpace(enc), ";")
			if strings.EqualFold(name, "gzip") {
				return true
			}
		}
	}
	return false
}
