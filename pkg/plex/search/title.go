package search

// The page of a title of the cloud's.
//
// A row of the cloud's that an app draws as one of the server's (a row
// without its source, search.go) is opened as one: the app asks this server
// for /library/metadata/{id}, and for a show /library/metadata/{id}/children,
// with the cloud's id, 24 hex digits where Plex's own are numbers. Plex has
// no such item and answers 404, which the app shows as an error (the owner's
// phone, 2026-12-30: "for entries not on cluster plex, we get an error when
// clicking"). So the divert answers those two itself, from the cloud's own
// page of the title and its own list of what the title holds (a show's
// seasons, a season's episodes), in the container Plex gives a library
// item's, for every account the rule adds the titles for, whatever its app:
// a page is asked of a row the divert wrote, and the answer it replaces is
// an error.
//
// Plex for iOS draws that page as it draws a library item's, and puts its
// own Watchlist button on it: the title's guid is Plex's own, and the app
// sends the press to Plex's cloud itself, with the member's account (the
// owner's phone, 2026-12-30, as a managed member: page and seasons answered
// here, the title on the member's Watchlist, and no other request that named
// the title reached this server). A managed member has no other way to a
// Watchlist in that app. What is on a member's Watchlist is clustarr's to
// act on.
//
// The cloud is asked with nothing of the caller, as a search is. It gives a
// page asked with no token for the better known titles only, and every page
// and every list for an account's (asked 2026-12-30: 12 of 40 pages with no
// token, all 40 with the server's own; a show's seasons with none, a
// season's episodes with a token alone). So a question it refuses is asked
// again with the server's own token (Config.Owner), which is the owner's
// account: Plex then knows that account asked for the title, and what the
// account has watched or listed is taken out of the answer. An account is
// answered the page of a title its share lets it be shown, by the rule a
// search holds to; any other request goes on to Plex, whose 404 it is.
//
// What else an app may ask of such an id (to play it, to mark it watched,
// its related titles) is left to Plex. Every request that names one is
// counted and, at debug, logged by its path and the names of its
// parameters, never a value, so that the next thing to answer is seen and
// not guessed.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
)

const (
	// What a request asks of a cloud title: its page, what it holds, or
	// anything else.
	titlePage     = "page"
	titleChildren = "children"
	titleOther    = "other"

	// TitleServed: the page, or the list, was answered from the cloud's.
	TitleServed = "served"
	// TitleObserved: a request that names a cloud title and is neither its
	// page nor its list; it went on to Plex.
	TitleObserved = "observed"
	// TitleNotTaken: the caller is not an account the rule adds the titles
	// for.
	TitleNotTaken = "not_taken"
	// TitleWithheld: the account's share does not let it be shown the
	// title.
	TitleWithheld = "withheld"
	// TitleUnknown: the cloud has no such title.
	TitleUnknown = "unknown"
	// TitleCloudFailed: the cloud did not answer, or not with the title.
	TitleCloudFailed = "cloud_failed"
	// TitleNotJSON: asked in XML, which the cloud does not write.
	TitleNotJSON = "not_json"

	// pageFor is how long what the cloud said of one title is kept (an app
	// asks a page more than once as it opens it), and pageSize how many.
	pageFor  = 10 * time.Minute
	pageSize = 512
	// libraryIdentifier is what Plex names itself in the container of a
	// library item's page.
	libraryIdentifier = "com.plexapp.plugins.library"
)

var (
	// titlePath is the page of a cloud title, or the list of what it holds.
	titlePath = regexp.MustCompile(`^/library/metadata/([0-9a-f]{24})(/children)?$`)
	// titleNamed finds a cloud title's id in a path or a parameter's value
	// (a key, a path, a uri).
	titleNamed = regexp.MustCompile(`(?:^|[/=])[0-9a-f]{24}(?:$|[/&?])`)

	errNoTitle = errors.New("the cloud has no such title")
)

// ownersOwn are the fields of a title that say what the asking account did
// with it. The cloud is asked with the server's own token when it refuses a
// question asked with none, and that account is the owner's.
var ownersOwn = []string{"userState", "viewCount", "viewOffset", "lastViewedAt", "userRating", "lastRatedAt", "viewedLeafCount", "skipCount"}

// kept is what the cloud said of one title: the metadata of its page, or
// of each thing it holds.
type kept struct {
	at   time.Time
	rows []json.RawMessage
}

// asksTitle reports what req asks of a cloud title: its id and titlePage
// or titleChildren, or titleOther with no id for a request that names one
// anywhere else. Empty when it names none.
func asksTitle(req *http.Request) (id, what string) {
	if m := titlePath.FindStringSubmatch(req.URL.Path); m != nil {
		if req.Method != http.MethodGet {
			return "", titleOther
		}
		if m[2] != "" {
			return m[1], titleChildren
		}
		return m[1], titlePage
	}
	if titleNamed.MatchString(req.URL.Path) {
		return "", titleOther
	}
	for name, values := range req.URL.Query() {
		switch name {
		case "key", "ratingKey", "path", "uri":
			if slices.ContainsFunc(values, titleNamed.MatchString) {
				return "", titleOther
			}
		}
	}
	return "", ""
}

// title answers a request that names a cloud title: its page or its list
// for an account the rule takes in that may be shown it, claimed; anything
// else is counted, logged at debug and left to Plex.
func (s *Search) title(ctx context.Context, req *http.Request, rule Rule, id, what string) (*http.Response, bool) {
	q := req.URL.Query()
	who := caller{platform: param(req, q, "X-Plex-Platform"), product: param(req, q, "X-Plex-Product"), route: what}
	token := param(req, q, "X-Plex-Token")
	left := func(result string) (*http.Response, bool) {
		s.cfg.Metrics.title(who, result)
		if s.cfg.Logger.Enabled(ctx, slog.LevelDebug) {
			s.cfg.Logger.DebugContext(ctx, "a request named a title of the cloud's", "method", req.Method, "path", pathShape(req.URL.Path),
				"params", paramNames(q), "platform", who.platform, "caller", s.asker(token), "result", result)
		}
		return nil, false
	}
	if what == titleOther {
		return left(TitleObserved)
	}
	account, out := s.leftOut(token, rule)
	if out != "" {
		return left(TitleNotTaken)
	}
	// The steps of a trial are for its accounts alone.
	var trial Trial
	if rule.Trial.takes(account) {
		trial = rule.Trial
	}
	if !strings.Contains(req.Header.Get("Accept"), "json") {
		return left(TitleNotJSON)
	}
	// The page is read for a list too: it says what kind the title is and
	// how it is rated, which is what the account's share goes by.
	page, err := s.titleRows(ctx, id, false)
	switch {
	case errors.Is(err, errNoTitle):
		return left(TitleUnknown)
	case err != nil:
		s.cfg.Logger.DebugContext(ctx, "the cloud catalogue did not give a title's page", "err", err)
		return left(TitleCloudFailed)
	}
	var md map[string]json.RawMessage
	if json.Unmarshal(page[0], &md) != nil || !permits(account, md) {
		return left(TitleWithheld)
	}
	mc := map[string]json.RawMessage{
		"allowSync":  json.RawMessage("false"),
		"identifier": json.RawMessage(`"` + libraryIdentifier + `"`),
	}
	var rows []json.RawMessage
	if what == titleChildren {
		held, err := s.titleRows(ctx, id, true)
		if err != nil && !errors.Is(err, errNoTitle) {
			s.cfg.Logger.DebugContext(ctx, "the cloud catalogue did not give what a title holds", "err", err)
			return left(TitleCloudFailed)
		}
		for _, raw := range held {
			var row map[string]json.RawMessage
			if json.Unmarshal(raw, &row) != nil {
				continue
			}
			delete(row, "source")
			if !apply(row, trial.Shape) {
				continue
			}
			if out, err := marshal(row); err == nil {
				rows = append(rows, out)
			}
		}
	} else {
		// What the app asks Plex to leave out of a page, it is not given.
		for _, values := range q["excludeElements"] {
			for name := range strings.SplitSeq(values, ",") {
				delete(md, strings.TrimSpace(name))
			}
		}
		delete(md, "source")
		if !apply(md, trial.Page) {
			return left(TitleCloudFailed)
		}
		out, err := marshal(md)
		if err != nil {
			return left(TitleCloudFailed)
		}
		rows = []json.RawMessage{out}
	}
	if rows == nil {
		rows = []json.RawMessage{}
	}
	var err1, err2 error
	mc["size"] = json.RawMessage(fmt.Sprint(len(rows)))
	mc["Metadata"], err1 = marshal(rows)
	contained(mc, trial.Page)
	body, err2 := marshal(map[string]any{"MediaContainer": mc})
	if err1 != nil || err2 != nil {
		return left(TitleCloudFailed)
	}
	s.cfg.Metrics.title(who, TitleServed)
	s.cfg.Logger.DebugContext(ctx, "a request named a title of the cloud's", "method", req.Method, "path", pathShape(req.URL.Path),
		"params", paramNames(q), "platform", who.platform, "caller", s.asker(token), "result", TitleServed, "rows", len(rows))
	return answer(req, http.Header{
		"Content-Type":    {"application/json"},
		"Cache-Control":   {"no-cache"},
		"X-Plex-Protocol": {"1.0"},
	}, body), true
}

// permits reports whether account may be shown the title whose page's
// metadata is md: by its share's limits for films or for shows (a season
// and an episode are a show's), and the content rating the page gives.
func permits(account plexaccounts.Account, md map[string]json.RawMessage) bool {
	var kind, rating string
	_ = json.Unmarshal(md["type"], &kind)
	_ = json.Unmarshal(md["contentRating"], &rating)
	if kind != "movie" {
		kind = "show"
	}
	l := limits(account, kind)
	switch {
	case l.NeedsLabel():
		return false
	case !l.NeedsRating():
		return true
	}
	return l.Allows(strings.TrimSpace(rating))
}

// titleRows is what the cloud says of its title id: the metadata of its
// page (one), or with children of each thing it holds. What the asking
// account did with a title is taken out. errNoTitle when the cloud has
// none.
func (s *Search) titleRows(ctx context.Context, id string, children bool) ([]json.RawMessage, error) {
	key := id
	if children {
		key += "/children"
	}
	s.mu.Lock()
	k, ok := s.pages[key]
	down := s.now().Before(s.downUntil)
	s.mu.Unlock()
	if ok && s.now().Sub(k.at) < pageFor {
		return k.rows, nil
	}
	if down {
		return nil, errCloudDown
	}
	rows, err := s.askTitle(ctx, key, id, children)
	if err != nil {
		if !errors.Is(err, errNoTitle) {
			s.cfg.CloudClient.CloseIdleConnections()
		}
		return nil, err
	}
	s.mu.Lock()
	if len(s.pages) >= pageSize {
		clear(s.pages)
	}
	s.pages[key] = kept{at: s.now(), rows: rows}
	s.mu.Unlock()
	return rows, nil
}

// askTitle asks the cloud path under its titles' pages: with nothing of the
// caller and no token, and again with the server's own when the cloud
// refuses that. No parameter goes with it: with one the cloud wants a token
// whatever the title.
func (s *Search) askTitle(ctx context.Context, path, id string, children bool) ([]json.RawMessage, error) {
	ask := func(token string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.Cloud+metadataPath+(&url.URL{Path: path}).EscapedPath(), nil)
		if err != nil {
			return 0, nil, errCloudRequest
		}
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("X-Plex-Token", token)
		}
		resp, err := s.cfg.CloudClient.Do(req)
		if err != nil {
			var asked *url.Error
			if errors.As(err, &asked) {
				err = asked.Err
			}
			return 0, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(io.LimitReader(resp.Body, titleBody+1))
		if err != nil {
			return 0, nil, err
		}
		return resp.StatusCode, body, nil
	}
	status, body, err := ask("")
	if err == nil && status == http.StatusUnauthorized && s.cfg.Owner != nil {
		if own := s.cfg.Owner(); own != "" {
			status, body, err = ask(own)
		}
	}
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusNotFound:
		return nil, errNoTitle
	case status != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", errCloudAnswer, status)
	case len(body) > titleBody:
		return nil, fmt.Errorf("%w: longer than %d bytes", errCloudAnswer, titleBody)
	}
	var doc struct {
		MediaContainer *struct {
			Metadata []map[string]json.RawMessage `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.MediaContainer == nil {
		return nil, fmt.Errorf("%w: not a title's", errCloudAnswer)
	}
	if !children {
		var key string
		if len(doc.MediaContainer.Metadata) != 1 || json.Unmarshal(doc.MediaContainer.Metadata[0]["ratingKey"], &key) != nil || key != id {
			return nil, fmt.Errorf("%w: not the title's page", errCloudAnswer)
		}
	}
	rows := make([]json.RawMessage, 0, len(doc.MediaContainer.Metadata))
	for _, md := range doc.MediaContainer.Metadata {
		for _, field := range ownersOwn {
			delete(md, field)
		}
		raw, err := marshal(md)
		if err != nil {
			return nil, fmt.Errorf("%w: not a title's", errCloudAnswer)
		}
		rows = append(rows, raw)
	}
	return rows, nil
}

var (
	hexID  = regexp.MustCompile(`[0-9a-f]{24}`)
	number = regexp.MustCompile(`/[0-9]+(/|$)`)
)

// pathShape is a path with the ids in it left out: which request it is,
// and nothing of what it is about.
func pathShape(path string) string {
	return number.ReplaceAllString(hexID.ReplaceAllString(path, "{id}"), "/{n}$1")
}

// paramNames are the names of q's parameters, sorted: never a value.
func paramNames(q url.Values) []string {
	names := make([]string, 0, len(q))
	for name := range q {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
