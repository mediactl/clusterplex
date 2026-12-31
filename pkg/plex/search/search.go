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
// accounts"), told by the token a search carries (pkg/plex/accounts).
//
// An account is shown of the cloud what its share lets it be shown of the
// library (owner, 2026-12-30: "We should filter the results based on the
// content rating settings for a managed user"). plex.tv writes a share's
// limits, a restriction profile's among them, as the content ratings it
// allows or leaves out; the cloud's search does not say a title's rating,
// but its page of one title does (GET /library/metadata/{id} with no token
// and no parameter: a parameter, or a second id, is answered 401). The
// cloud gives that page to anyone for the titles it has a public page of,
// the better known ones, and answers 401 for the rest (75 of 95 titles
// over ten searches were given, 2026-12-30). So for an account with such a
// limit each title's rating is read there and kept, and a title whose
// rating the share does not allow, or whose rating was not given, is not
// added.
//
// How a title is written depends on what the app does with a row, and that
// is told by whether its search asks for media that is not the library's
// (includeExternalMedia=1). Plex Web asks so, and draws a row by its source:
// it is given each title exactly as the cloud wrote it, and opens Plex's own
// page of it.
//
// Plex for iOS does not ask (2026.24.1, build 2364: searchTypes and limit
// alone). It takes every row of the server's answer for an item of the
// server's, and a row that names the Discover provider as its source made it
// throw its whole screen away a third of a second after the answer came (the
// app's own log, 2026-12-30: after each of the eight answers the divert
// wrote for a managed member, the root's hooks cleaned up and nothing more
// was logged until the app was started again; after none of the ten Plex
// wrote). The same row without its source it draws (the owner's phone,
// 2026-12-30), and opens as it opens any item of the server's: by asking
// this server for the title's page, which the divert answers from the
// cloud's (title.go). On that page the app offers its own Watchlist button,
// and the member's press goes from the app to Plex's cloud (the owner,
// 2026-12-30, as a managed member: "I searched, tapped, got to the page and
// added to watchlist - so this looks perfect"). So a search that does not
// ask, by an app seen to do all of that (asOwnPlatforms), gains the titles
// with no source, each otherwise as the cloud wrote it. Any other app that
// does not ask is left to Plex: what it makes of such a row is not known,
// and is found out on an account on trial (trial.go) before it is added
// here.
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
	"unicode/utf8"

	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
)

const (
	// DefaultCloud is Plex's cloud catalogue, the Discover provider.
	DefaultCloud = "https://discover.provider.plex.tv"

	// libraryPath is the library's search, which the titles are added to;
	// hubsPath is the older search some apps may still ask, only counted.
	libraryPath = "/library/search"
	hubsPath    = "/hubs/search"
	// externalMedia is the parameter a search sets to 1 when its app also
	// draws rows that are not the library's.
	externalMedia = "includeExternalMedia"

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

	// metadataPath is the cloud's page of one title, where its content
	// rating is; titleBody caps one (26 KiB for a film with a long cast).
	metadataPath = "/library/metadata/"
	titleBody    = 1 << 20
	// ratingFor is how long a title's content rating is kept, unratedFor
	// one the cloud gave none for (a film not out yet gets one), and
	// ratingSize how many are kept.
	ratingFor  = 24 * time.Hour
	unratedFor = time.Hour
	ratingSize = 4096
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
	// ResultUnknown: whose the search's token is is not known (plex.tv's
	// list does not name it, or has not been read), and so neither is what
	// that account may be shown: it gains nothing.
	ResultUnknown = "unknown"
	// ResultNotTitles: the search names no words, or asks for neither
	// movies nor shows.
	ResultNotTitles = "not_titles"
	// ResultPaged: the search asks for a page of the answer.
	ResultPaged = "paged"
	// ResultLibraryOnly: the search does not ask for media that is not
	// the library's (includeExternalMedia), and its app is not one seen to
	// draw a title of the cloud's as a row of the server's own
	// (asOwnPlatforms): it is given none.
	ResultLibraryOnly = "library_only"
	// ResultNotJSON: the search asks for XML, which the cloud does not
	// write its titles in.
	ResultNotJSON = "not_json"
	// ResultGuide: the answer carries rows of the server's Live TV guide
	// (guide.go) and no title of the cloud's: the search was not one that
	// gains those.
	ResultGuide = "guide"
	// ResultGuideNone: the guide was asked and no row of it was added: it
	// has none for the words, the caller has no guide, or it did not
	// answer in time. The answer is Plex's as it wrote it.
	ResultGuideNone = "guide_none"
	// ResultTrial: the search does not ask for media that is not the
	// library's and its account is on trial (trial.go): the answer carries
	// the cloud's titles, each reshaped by the trial's steps and not as
	// the rule would write them.
	ResultTrial = "trial"
	// ResultPlexFailed: Plex did not answer the search asked on the
	// caller's behalf; the caller's own request went on to it.
	ResultPlexFailed = "plex_failed"
	// ResultCloudFailed: the cloud did not answer in time.
	ResultCloudFailed = "cloud_failed"
	// ResultCheckFailed: Plex did not say which of the cloud's titles the
	// library holds, so none was added.
	ResultCheckFailed = "check_failed"
)

// Why a title the library lacks was not added, the withheld metric's
// reason label.
const (
	// WithheldRating: the account's share does not allow the title's
	// content rating.
	WithheldRating = "rating"
	// WithheldUnrated: the share allows only some ratings and the title
	// has none.
	WithheldUnrated = "unrated"
	// WithheldUnread: the share holds titles to a rating and this one's
	// was not given: the cloud gives its page to an account alone, or did
	// not answer.
	WithheldUnread = "unread"
	// WithheldLabel: the share shows only what carries a label, and no
	// title outside the library carries one.
	WithheldLabel = "label"
)

var (
	errNoLogger     = errors.New("search: Logger is required")
	errCloudRequest = errors.New("the request could not be made")
	errCloudAnswer  = errors.New("the cloud's answer is no use")
	errCloudDown    = errors.New("the cloud failed several searches in a row and is not asked for now")
)

// asOwnPlatforms are the apps, by X-Plex-Platform, whose search of the
// library alone gains the cloud's titles as rows of the server's own: those
// seen to draw such a row, to open it by asking this server for the title's
// page, and to draw that page (Plex for iOS 2026.24.1 on the owner's phone,
// 2026-12-30). An app is added here when it has been seen to do all three,
// on an account on trial: one that fails on such a row fails as Plex for iOS
// did on a row with a source, with its whole screen.
var asOwnPlatforms = []string{"iOS"}

// asOwn is what makes a title of the cloud's a row such an app takes for
// one of the server's: it names no source. Nothing else of the row changes:
// its key is already the path of its page on this server, where the divert
// answers it.
var asOwn = []Step{{do: stepDrop, field: "source"}}

// drawsAsOwn reports whether an app of platform is one of asOwnPlatforms.
func drawsAsOwn(platform string) bool {
	return slices.ContainsFunc(asOwnPlatforms, func(p string) bool { return strings.EqualFold(p, platform) })
}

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
	// Everyone has them added for every account but the owner's. Without
	// it they are added for the managed accounts of the owner's Plex Home
	// alone, which are the ones Plex gives no cloud search. Either way an
	// account that is not known gets none: what it may be shown is not
	// known either. (With no directory of accounts at all, Config.Who nil,
	// Everyone is every search.)
	Everyone bool
	// Guide has a search of the library that asks for Live TV, by an app
	// that asks the guide nowhere else, gain the rows of the server's Live
	// TV guide (guide.go), whoever asks: Plex answers the guide as the
	// caller. It needs neither Add nor the cloud.
	Guide bool
	// Trial gives the accounts it names the cloud's titles in a search
	// that does not ask for media outside the library, whatever the app,
	// reshaped by its steps in place of the rule's own (trial.go).
	Trial Trial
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
	// ratings are the content ratings read of the cloud's titles, by id.
	ratings map[string]rated
	// pages are what the cloud said of its titles, by id: a page, and
	// under "{id}/children" what the title holds (title.go).
	pages map[string]kept
	now   func() time.Time
}

// title is one of the cloud's, as it wrote it: its guid, its kind (movie
// or show) and the id of its page.
type title struct {
	guid, kind, key string
	raw             json.RawMessage
}

// rated is a title's content rating as the cloud gave it; empty is none.
// refused is a title whose page the cloud gives to an account alone: its
// rating is not known.
type rated struct {
	at      time.Time
	rating  string
	refused bool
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
	return &Search{cfg: c, cache: map[string]cached{}, ratings: map[string]rated{}, pages: map[string]kept{}, now: time.Now}, nil
}

// Divert is the proxy's Divert for a search. It claims a search of the
// library that it asked Plex on the caller's behalf, and answers with what
// Plex said, the cloud's titles the library lacks and, for an app that
// asks the guide nowhere else, the rows of the server's Live TV guide
// (guide.go); any other request, and any search it has a doubt about
// before asking Plex, goes on to Plex as it came.
func (s *Search) Divert(ctx context.Context, req *http.Request) (*http.Response, bool) {
	if req.URL.Path != libraryPath && req.URL.Path != hubsPath {
		// A request that names a title of the cloud's is one an app made
		// of a row the search added: answered or watched while the search
		// adds titles, and Plex's alone otherwise.
		if id, what := asksTitle(req); what != "" && s.cfg.Rule != nil {
			if rule := s.cfg.Rule(); rule.Add {
				return s.title(ctx, req, rule, id, what)
			}
		}
		return nil, false
	}
	if req.Method != http.MethodGet {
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
	if (!rule.Add && !rule.Guide) || req.URL.Path == hubsPath {
		s.done(ctx, who, ResultObserved, 0)
		return nil, false
	}
	words := strings.TrimSpace(q.Get("query"))
	types := titleTypes(q.Get("searchTypes"))
	guide := rule.Guide && asksGuide(who.platform, q.Get("searchTypes"))
	switch {
	case words == "" || (types == "" && !guide):
		s.done(ctx, who, ResultNotTitles, 0)
		return nil, false
	case param(req, q, "X-Plex-Container-Start") != "" || param(req, q, "X-Plex-Container-Size") != "":
		s.done(ctx, who, ResultPaged, 0)
		return nil, false
	case !strings.Contains(req.Header.Get("Accept"), "json"):
		s.done(ctx, who, ResultNotJSON, 0)
		return nil, false
	}
	// left is why the search gains no title of the cloud's; a search that
	// gains neither those nor the guide's rows goes on to Plex.
	var (
		account plexaccounts.Account
		left    string
		// shape is the steps each title's row goes through, nil for a row
		// as the cloud wrote it, and became what the search is counted as
		// when it gains one.
		shape  *[]Step
		became = ResultAdded
	)
	switch {
	case !rule.Add:
		left = ResultObserved
	case types == "":
		left = ResultNotTitles
	case q.Get(externalMedia) != "1":
		// The app draws every row as one of the server's. One seen to
		// draw a title so, and to open it, gains the titles with no
		// source; an account on trial gains them by the trial's steps,
		// whatever its app; any other search is Plex's.
		left = ResultLibraryOnly
		if own := drawsAsOwn(who.platform); own || len(rule.Trial.Accounts) > 0 {
			on, out := s.leftOut(param(req, q, "X-Plex-Token"), rule)
			switch {
			case out == "" && rule.Trial.takes(on):
				account, left, shape, became = on, "", &rule.Trial.Shape, ResultTrial
			case own:
				account, left, shape = on, out, &asOwn
			}
		}
	default:
		account, left = s.leftOut(param(req, q, "X-Plex-Token"), rule)
	}
	if left != "" && !guide {
		s.done(ctx, who, left, 0)
		return nil, false
	}

	// The cloud is asked while Plex is: for its titles, and then for the
	// rating of each when the account's share has a say in that. Both
	// within the one wait a search has for the cloud. So is the guide.
	var found chan []title
	if left == "" {
		found = make(chan []title, 1)
		go func() {
			ctx, cancel := context.WithTimeout(ctx, cloudTimeout)
			defer cancel()
			titles, err := s.cloud(ctx, words, types, param(req, q, "X-Plex-Language"))
			if err != nil {
				s.cfg.Logger.DebugContext(ctx, "the cloud catalogue did not answer a search", "err", err)
			}
			s.rate(ctx, account, titles)
			found <- titles
		}()
	}
	var listed chan []json.RawMessage
	if guide {
		listed = make(chan []json.RawMessage, 1)
		go func() { listed <- s.guideRows(ctx, req, q) }()
	}
	body, header, ok := s.plex(ctx, req, req.URL.RequestURI())
	if !ok {
		s.done(ctx, who, ResultPlexFailed, 0)
		return nil, false
	}
	if !strings.Contains(header.Get("Content-Type"), "json") {
		s.done(ctx, who, ResultNotJSON, 0)
		return answer(req, header, body), true
	}
	out, added, result := body, 0, left
	if left == "" {
		if titles := <-found; titles == nil {
			result = ResultCloudFailed
		} else {
			out, added, result = s.add(ctx, req, q, body, account, titles, shape, became)
		}
	}
	if guide {
		// The guide's rows go after the answer's own and the cloud's. What
		// became of the search is what became of the cloud's titles when
		// it is one that gains those.
		rows := <-listed
		if s.cfg.Logger.Enabled(ctx, slog.LevelDebug) {
			// Who asked and how much they had typed, never what: which of
			// an app's searches gained nothing of the guide, and whose.
			s.cfg.Logger.DebugContext(ctx, "the Live TV guides were asked a search", "platform", who.platform,
				"caller", s.asker(param(req, q, "X-Plex-Token")), "letters", utf8.RuneCountInString(words), "rows", len(rows))
		}
		with, ok := appended(out, rows)
		switch {
		case ok && len(rows) > 0:
			out = with
			s.cfg.Metrics.guide(len(rows))
			if left != "" {
				result = ResultGuide
			}
		case left != "":
			result = ResultGuideNone
		}
	}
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

// leftOut is whose the search that carries token is, and why it gains
// nothing under rule, as a result; empty when it gains the cloud's titles,
// those the account may be shown.
func (s *Search) leftOut(token string, rule Rule) (plexaccounts.Account, string) {
	if s.cfg.Owner != nil && token != "" {
		if own := s.cfg.Owner(); own != "" && subtle.ConstantTimeCompare([]byte(token), []byte(own)) == 1 {
			return plexaccounts.Account{Owner: true}, ResultOwner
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
		return account, ResultOwner
	case !known && (s.cfg.Who != nil || !rule.Everyone):
		return account, ResultUnknown
	case rule.Everyone:
		return account, ""
	case !account.Managed:
		return account, ResultNotManaged
	}
	return account, ""
}

// asker is whose a search is, for the log: owner, managed, not_managed
// (a friend) or unknown (plex.tv's lists do not name the token).
func (s *Search) asker(token string) string {
	if _, out := s.leftOut(token, Rule{}); out != "" {
		return out
	}
	return "managed"
}

// limits are what account's share lets it be shown of a title of kind.
func limits(account plexaccounts.Account, kind string) plexaccounts.Limits {
	if kind == "show" {
		return account.Shows
	}
	return account.Movies
}

// rate reads, from the cloud, the content rating of each of titles that
// account's share holds to one and that is not kept already; all at once,
// since each is a request of its own. One that cannot be read is not kept:
// the title is then not added.
func (s *Search) rate(ctx context.Context, account plexaccounts.Account, titles []title) {
	var ask []title
	s.mu.Lock()
	down := s.now().Before(s.downUntil)
	for _, t := range titles {
		if _, kept := s.ratingKept(t.key); !kept && t.key != "" && limits(account, t.kind).NeedsRating() {
			ask = append(ask, t)
		}
	}
	s.mu.Unlock()
	if len(ask) == 0 || down {
		return
	}
	var (
		wg     sync.WaitGroup
		failed error
		once   sync.Once
	)
	for _, t := range ask {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rating, refused, err := s.askRating(ctx, t.key)
			if err != nil {
				once.Do(func() { failed = err })
				return
			}
			s.mu.Lock()
			if len(s.ratings) >= ratingSize {
				clear(s.ratings)
			}
			s.ratings[t.key] = rated{at: s.now(), rating: rating, refused: refused}
			s.mu.Unlock()
		}()
	}
	wg.Wait()
	if failed != nil {
		s.cfg.Logger.DebugContext(ctx, "the cloud catalogue did not give a title's content rating", "err", failed)
		s.cfg.CloudClient.CloseIdleConnections()
	}
}

// ratingKept is what is kept of the content rating of the cloud's title
// key; false when nothing is, or what is kept is old. The caller holds
// s.mu.
func (s *Search) ratingKept(key string) (rated, bool) {
	r, ok := s.ratings[key]
	switch {
	case !ok:
		return rated{}, false
	case r.refused || r.rating == "":
		return r, s.now().Sub(r.at) < unratedFor
	}
	return r, s.now().Sub(r.at) < ratingFor
}

// askRating asks the cloud for the content rating of its title key: empty
// when the title has none. Nothing goes with the question: with a token it
// would be the account's own page, and with any parameter the cloud wants
// a token.
func (s *Search) askRating(ctx context.Context, key string) (rating string, refused bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.Cloud+metadataPath+url.PathEscape(key), nil)
	if err != nil {
		return "", false, errCloudRequest
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.cfg.CloudClient.Do(req)
	if err != nil {
		var asked *url.Error
		if errors.As(err, &asked) {
			err = asked.Err
		}
		return "", false, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, titleBody+1))
	switch {
	case err != nil:
		return "", false, err
	case resp.StatusCode == http.StatusUnauthorized:
		return "", true, nil
	case resp.StatusCode != http.StatusOK:
		return "", false, fmt.Errorf("%w: status %d", errCloudAnswer, resp.StatusCode)
	case len(body) > titleBody:
		return "", false, fmt.Errorf("%w: longer than %d bytes", errCloudAnswer, titleBody)
	}
	var doc struct {
		MediaContainer *struct {
			Metadata []struct {
				RatingKey     string `json:"ratingKey"`
				ContentRating string `json:"contentRating"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.MediaContainer == nil || len(doc.MediaContainer.Metadata) != 1 || doc.MediaContainer.Metadata[0].RatingKey != key {
		return "", false, fmt.Errorf("%w: not the title's page", errCloudAnswer)
	}
	return strings.TrimSpace(doc.MediaContainer.Metadata[0].ContentRating), false, nil
}

// shown reports whether account may be shown the cloud's title t, and why
// not, as a withheld reason.
func (s *Search) shown(account plexaccounts.Account, t title) (bool, string) {
	l := limits(account, t.kind)
	if l.NeedsLabel() {
		return false, WithheldLabel
	}
	if !l.NeedsRating() {
		return true, ""
	}
	s.mu.Lock()
	r, kept := s.ratingKept(t.key)
	s.mu.Unlock()
	switch {
	case !kept || r.refused:
		return false, WithheldUnread
	case l.Allows(r.rating):
		return true, ""
	case r.rating == "":
		return false, WithheldUnrated
	}
	return false, WithheldRating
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

// page is the id of the cloud's page of one of its titles, which the cloud
// writes as the title's ratingKey. (Plex's own rows have a ratingKey too,
// of another kind; it is not read.)
type page struct {
	Metadata struct {
		RatingKey string `json:"ratingKey"`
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
				// A title with no page id is one whose rating cannot be
				// read: it is added only for an account no rating limits.
				var p page
				_ = json.Unmarshal(raw, &p)
				titles = append(titles, title{guid: r.Metadata.GUID, kind: r.Metadata.Type, key: p.Metadata.RatingKey, raw: raw})
			}
		}
	}
	return titles, true
}

// add is Plex's answer with the titles the caller's library lacks, and
// account may be shown, added: the answer, how many it gained, and what
// became of the search. An answer it cannot read, and a library it cannot
// ask, leave the answer as Plex wrote it. With a shape each title's row is
// reshaped by it (a row for an app that takes it for the server's own, or a
// trial's, trial.go), and one that does not come out of that is not added.
// became is what a search that gains a title is counted as.
func (s *Search) add(ctx context.Context, req *http.Request, q url.Values, body []byte, account plexaccounts.Account, titles []title, shape *[]Step, became string) ([]byte, int, string) {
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
	added, result := 0, ResultNone
	for _, t := range lacking {
		if held[t.guid] {
			continue
		}
		if ok, why := s.shown(account, t); !ok {
			s.cfg.Metrics.withhold(why)
			continue
		}
		row := t.raw
		if shape != nil {
			if row = reshaped(t.raw, *shape); row == nil {
				continue
			}
		}
		results = append(results, row)
		added++
		result = became
	}
	if added == 0 {
		return body, 0, ResultNone
	}
	out, err := rewritten(doc, mc, results)
	if err != nil {
		return body, 0, ResultNotJSON
	}
	return out, added, result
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
