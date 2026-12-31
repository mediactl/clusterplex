package search_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
	plexsearch "github.com/mediactl/clusterplex/pkg/plex/search"
	"github.com/mediactl/clusterplex/pkg/proxy"
)

// The titles of testdata/cloud.json, which is the first four of what Plex's
// cloud catalogue answered a search for "dune" asked with no token on
// 2026-12-29, each as it wrote it.
const (
	dune1984  = "plex://movie/5d7768273c3c2a001fbcb51a"
	dune2021  = "plex://movie/5d776cac47dd6e001f6ee059"
	prophecy  = "plex://show/5e161279168f3f001e447a5c"
	partThree = "plex://movie/65d514b7e0e20b8c84ece2f6"

	ownerToken  = "the-servers-own-token"
	memberToken = "a-members-server-token"
	// The other accounts the rig's directory knows: one of the owner's
	// devices, a friend, a managed account under a restriction profile,
	// and two managed accounts whose share has a filter of its own.
	deviceToken = "an-owners-devices-token"
	friendToken = "a-friends-server-token"
	kidToken    = "a-kids-server-token"
	teenToken   = "a-teens-server-token"
	labelToken  = "a-labelled-members-server-token"

	// The titles of testdata/cloud-bluey.json, the first four of what the
	// cloud answered a search for "bluey" asked with no token on
	// 2026-12-30: two shows it rates TV-Y, a film not out yet that it
	// gives no rating, and a show it rates TV-MA.
	bluey         = "plex://show/5d9c090e705e7a001e6e94d8"
	blueyMovie    = "plex://movie/6762b9c5a837f69ad3438f79"
	blueyMinis    = "plex://show/667091302f902432f52bd596"
	blueMountain  = "plex://show/5d9c08344eefaa001f5d81cd"
	askedForBluey = "/library/search?query=bluey&limit=100&searchTypes=movies%2Cmusic%2Cpeople%2Ctv&includeCollections=1&includeExternalMedia=1"

	// youngerKid is the filter plex.tv gave, as both filterMovies and
	// filterTelevision, the member of the owner's Home under the Younger
	// Kid restriction profile (read 2026-12-30): Plex's own list.
	youngerKid = "contentRating=G%2CTV-G%2CTV-Y%2Cgb%2FUc%2Cgb%2FU%2CUK%3A+Uc%2CUK%3A+U%2Cde%2F0%2CFSK+0%2CAb+0+Jahren%2Cau%2FG%2Cca%2FG%2Cfr%2FTous+publics%2Cfr%2FU%2Cbr%2FL%2Cbr%2FLivre%2Cch%2F0%2Cnl%2FAL%2Ces%2FAPTA%2Cdk%2FA%2Ckr%2FA%2Cse%2FBtl%2CCSM+3%2CCSM+4%2CCSM+5%2C0%2C0%2B%2C2%2C3%2C4%2C5%2CUS%2FG%2CUS%2FTV-G%2CUS%2FTV-Y"

	// asked is what Plex Web 4.163.0 asks the library when its user types
	// (the capture of 2026-12-29), but the words.
	asked = "/library/search?query=dune&limit=100&searchTypes=movies%2Cmusic%2Cpeople%2Ctv&includeCollections=1&includeExternalMedia=1"

	// askedByIOS is what Plex for iOS 2026.24.1 (build 2364) asks the
	// library when its user types (the app's own log of 2026-12-30), but
	// the words: it asks for no media that is not the library's.
	askedByIOS = "/library/search?query=dune&searchTypes=availabilityPlatforms%2Ccategories%2Clivetv%2Cmovies%2Cmusic%2CotherVideos%2Cpeople%2Cphotos%2Ctvod%2Ctv&limit=100"
)

// plexStub answers as Plex does the two requests the divert makes of it.
// Its rows are made up: the shapes are those of the owner's server, the
// data is not.
type plexStub struct {
	mu sync.Mutex
	// listed are the guids the search answers, held the ones the library
	// holds besides (a search stops at its limit).
	listed, held []string
	// searchStatus and allStatus, when set, are answered in place of 200.
	searchStatus, allStatus int
	// xml has the search answered in XML whatever was asked.
	xml bool
	// pad is added to each listed row's summary, to make an answer long.
	pad      string
	searches []*http.Request
	alls     []*http.Request
	// providers is what /media/providers answers (none: 404), and guide
	// what a Live TV guide's search answers, by its path; providersStatus
	// and guideStatus, when set, are answered in place of 200, and guideXML
	// has a guide answer in XML. lists and guided are what was asked.
	providers                    []byte
	guide                        map[string][]byte
	providersStatus, guideStatus int
	guideXML                     bool
	lists, guided                []*http.Request
}

func row(guid string, n int, pad string) map[string]any {
	kind := "movie"
	if strings.HasPrefix(guid, "plex://show/") {
		kind = "show"
	}
	return map[string]any{
		"ratingKey": n, "key": "/library/metadata/" + string(rune('0'+n)), "guid": guid, "type": kind,
		"title": "A title of the library's", "librarySectionTitle": "Movies", "summary": "Its summary & more." + pad,
		"thumb": "/library/metadata/1/thumb/1?a=1&b=2",
	}
}

// write is v as Plex writes JSON: an & is an &.
func write(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func (p *plexStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("X-Plex-Protocol", "1.0")
	w.Header().Set("Access-Control-Allow-Origin", "https://app.plex.tv")
	w.Header().Set("Etag", `"an-etag-of-plexs-own-body"`)
	w.Header().Set("X-Plex-Content-Original-Length", "29")
	w.Header().Set("X-Plex-Content-Compressed-Length", "49")
	switch r.URL.Path {
	case "/library/search":
		p.searches = append(p.searches, r)
		if p.searchStatus != 0 {
			w.WriteHeader(p.searchStatus)
			return
		}
		if p.xml {
			w.Header().Set("Content-Type", "text/xml;charset=utf-8")
			_, _ = io.WriteString(w, `<MediaContainer size="0"></MediaContainer>`)
			return
		}
		results := []any{map[string]any{"score": 0.5, "Directory": map[string]any{"type": "person", "tag": "Someone"}}}
		for i, guid := range p.listed {
			results = append(results, map[string]any{"score": 0.9, "Metadata": row(guid, i+1, p.pad)})
		}
		w.Header().Set("Content-Type", "application/json")
		write(w, map[string]any{"MediaContainer": map[string]any{"size": len(results), "SearchResult": results}})
	case "/library/all":
		p.alls = append(p.alls, r)
		if p.allStatus != 0 {
			w.WriteHeader(p.allStatus)
			return
		}
		mc := map[string]any{"size": 0, "totalSize": 0, "offset": 0, "allowSync": false, "identifier": "com.plexapp.plugins.library"}
		var rows []any
		for _, guid := range strings.Split(r.URL.Query().Get("guid"), ",") {
			if slices.Contains(p.held, guid) || slices.Contains(p.listed, guid) {
				rows = append(rows, row(guid, len(rows)+1, ""))
			}
		}
		if len(rows) > 0 {
			mc["Metadata"], mc["size"], mc["totalSize"] = rows, len(rows), len(rows)
		}
		w.Header().Set("Content-Type", "application/json")
		write(w, map[string]any{"MediaContainer": mc})
	case "/media/providers":
		p.lists = append(p.lists, r)
		switch {
		case p.providersStatus != 0:
			w.WriteHeader(p.providersStatus)
		case p.providers == nil:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(p.providers)
		}
	default:
		body, ok := p.guide[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		p.guided = append(p.guided, r)
		switch {
		case p.guideStatus != 0:
			w.WriteHeader(p.guideStatus)
		case p.guideXML:
			w.Header().Set("Content-Type", "text/xml;charset=utf-8")
			_, _ = io.WriteString(w, `<MediaContainer size="0"></MediaContainer>`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		}
	}
}

// cloudStub answers as Plex's cloud catalogue does, and keeps what it was
// asked, each request as it came off the wire. A search is answered body.
// A title's page is answered from testdata/titles: each file is what the
// cloud answered GET /library/metadata/{id} asked with no token on
// 2026-12-30, less the title's lists (its cast, its artwork, where it
// streams: `.MediaContainer.Metadata[0] |= with_entries(select(.value |
// type != "array"))`), and, as the cloud does, only when the request
// carries no parameter and no token.
type cloudStub struct {
	mu     sync.Mutex
	body   []byte
	status int
	// asked are the searches and pages the ids of the title pages asked;
	// pageStatus, when set, is answered a page in place of 200, and
	// pageBody in place of the title's own page.
	asked      []string
	pages      []string
	pageStatus int
	pageBody   []byte
	dumps      []string
	// accountOnly are the ids whose page, and the ids whose list of what
	// they hold ("{id}/children"), the cloud gives an account alone: asked
	// with the owner's token, and refused with none. pageTokens are the
	// tokens the pages and lists were asked with, in order.
	accountOnly []string
	pageTokens  []string
}

func (c *cloudStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	dump, _ := httputil.DumpRequest(r, true)
	c.dumps = append(c.dumps, string(dump))
	if id, ok := strings.CutPrefix(r.URL.Path, "/library/metadata/"); ok {
		c.pages = append(c.pages, id)
		token := r.Header.Get("X-Plex-Token")
		c.pageTokens = append(c.pageTokens, token)
		// What a title holds is testdata/children/{id}.json, in the shape
		// the cloud answered /library/metadata/{id}/children, every value
		// made up; so are the titles whose ids repeat two digits.
		file := "testdata/titles/" + path.Base(id) + ".json"
		if of, held := strings.CutSuffix(id, "/children"); held {
			file = "testdata/children/" + path.Base(of) + ".json"
		}
		page, err := os.ReadFile(file)
		switch {
		case c.pageStatus != 0:
			w.WriteHeader(c.pageStatus)
			return
		case r.URL.RawQuery != "" || strings.Contains(id, ",") || (token != "" && token != ownerToken) || (token == "" && slices.Contains(c.accountOnly, id)):
			w.WriteHeader(http.StatusUnauthorized)
			return
		case err != nil:
			w.WriteHeader(http.StatusNotFound)
			return
		case c.pageBody != nil:
			page = c.pageBody
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(page)
		return
	}
	c.asked = append(c.asked, r.URL.RequestURI())
	if c.status != 0 {
		w.WriteHeader(c.status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(c.body)
}

// paged is the ids of the title pages the cloud was asked, sorted.
func (c *cloudStub) paged() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := slices.Clone(c.pages)
	slices.Sort(out)
	return out
}

func (c *cloudStub) set(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
}

func (c *cloudStub) times() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.asked)
}

type rig struct {
	plex   *plexStub
	cloud  *cloudStub
	search *plexsearch.Search
	reg    *prometheus.Registry
	target string
	// rule is what Rule answers; a test may change it between searches.
	rule plexsearch.Rule
	// logged is what the Search logged, debug lines included, as JSON.
	logged *lockedBuffer
}

// lockedBuffer is a buffer the Search's goroutines may write while a test
// reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// who is the rig's directory of accounts, as pkg/plex/accounts answers:
// each share's filters read by that package from the strings plex.tv
// writes. The member's is what clustarr's shares carry, a label left out.
func who(token string) (plexaccounts.Account, bool) {
	limits := plexaccounts.ParseLimits
	a, known := map[string]plexaccounts.Account{
		memberToken: {ID: 11, Managed: true, Movies: limits("", "label!=A+label+left+out"), Shows: limits("", "label!=A+label+left+out")},
		kidToken:    {ID: 12, Managed: true, Profile: "little_kid", Movies: limits("", youngerKid), Shows: limits("", youngerKid)},
		friendToken: {ID: 13},
		deviceToken: {Owner: true},
		teenToken:   {ID: 14, Managed: true, Movies: limits("", "contentRating!=R%2CPG-13"), Shows: limits("", "")},
		labelToken:  {ID: 15, Managed: true, Movies: limits("", "label=Family+night"), Shows: limits("", "contentRating!=TV-MA")},
	}[token]
	return a, known
}

// newRig is a Search between a Plex and a cloud, built as the manager
// builds one: mode add unless observe, for the managed accounts alone, and
// with add the Live TV guide's rows.
func newRig(t *testing.T, observe bool) *rig {
	t.Helper()
	fixture, err := os.ReadFile("testdata/cloud.json")
	require.NoError(t, err)
	r := &rig{plex: &plexStub{}, cloud: &cloudStub{body: fixture}, reg: prometheus.NewRegistry(), rule: plexsearch.Rule{Add: !observe, Guide: !observe}, logged: &lockedBuffer{}}
	plex := httptest.NewServer(r.plex)
	t.Cleanup(plex.Close)
	cloud := httptest.NewServer(r.cloud)
	t.Cleanup(cloud.Close)
	r.target = strings.TrimPrefix(plex.URL, "http://")
	r.search, err = plexsearch.New(plexsearch.Config{
		Plex: r.target, Cloud: cloud.URL,
		Rule:    func() plexsearch.Rule { return r.rule },
		Who:     who,
		Owner:   func() string { return ownerToken },
		Metrics: plexsearch.NewMetrics(r.reg),
		Logger:  slog.New(slog.NewJSONHandler(r.logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	require.NoError(t, err)
	return r
}

// search is a member's search, as a browser app sends it: its token and
// client parameters in the query.
func search(uri string, header map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, uri, nil)
	req.Header.Set("Accept", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	return req
}

func asMember(uri string) string {
	return uri + "&X-Plex-Token=" + memberToken + "&X-Plex-Platform=Chrome&X-Plex-Product=Plex%20Web&X-Plex-Client-Identifier=a-clients-identifier"
}

type answered struct {
	MediaContainer struct {
		Size         int `json:"size"`
		SearchResult []struct {
			Score    float64         `json:"score"`
			Metadata json.RawMessage `json:"Metadata"`
		} `json:"SearchResult"`
	} `json:"MediaContainer"`
}

func read(t *testing.T, resp *http.Response) (answered, []byte) {
	t.Helper()
	require.NotNil(t, resp)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var a answered
	require.NoError(t, json.Unmarshal(body, &a), string(body))
	return a, body
}

func guids(t *testing.T, a answered) []string {
	t.Helper()
	var out []string
	for _, r := range a.MediaContainer.SearchResult {
		if r.Metadata == nil {
			continue
		}
		var m struct {
			GUID string `json:"guid"`
		}
		require.NoError(t, json.Unmarshal(r.Metadata, &m))
		out = append(out, m.GUID)
	}
	return out
}

// withheld is the count of the titles not added for reason.
func (r *rig) withheld(t *testing.T, reason string) float64 {
	t.Helper()
	families, err := r.reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != "clusterplex_search_titles_withheld_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "reason" && l.GetValue() == reason {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func (r *rig) counted(t *testing.T, platform, route, result string) float64 {
	t.Helper()
	families, err := r.reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != "clusterplex_search_requests_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["platform"] == platform && labels["route"] == route && labels["result"] == result {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// cloudTitle is the fixture's result for guid, as the cloud wrote it.
func cloudTitle(t *testing.T, guid string) string {
	t.Helper()
	fixture, err := os.ReadFile("testdata/cloud.json")
	require.NoError(t, err)
	var doc struct {
		MediaContainer struct {
			SearchResults []struct {
				SearchResult []json.RawMessage `json:"SearchResult"`
			} `json:"SearchResults"`
		} `json:"MediaContainer"`
	}
	require.NoError(t, json.Unmarshal(fixture, &doc))
	for _, raw := range doc.MediaContainer.SearchResults[0].SearchResult {
		if strings.Contains(string(raw), `"`+guid+`"`) {
			return string(raw)
		}
	}
	t.Fatalf("the fixture has no %s", guid)
	return ""
}

// A member's search gains the cloud's titles the library lacks, each as the
// cloud wrote it and after Plex's own: not one the answer already lists,
// and not one the library holds that the answer left out.
func TestTheCloudsTitlesTheLibraryLacksAreAdded(t *testing.T) {
	r := newRig(t, false)
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}

	resp, claimed := r.search.Divert(context.Background(), search(asMember(asked), nil))
	require.True(t, claimed)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	a, body := read(t, resp)

	assert.Equal(t, []string{dune2021, prophecy, partThree}, guids(t, a), "Plex's own first, then the two the library lacks")
	assert.Equal(t, 4, a.MediaContainer.Size, "the person, the library's title and the two added")
	require.Len(t, a.MediaContainer.SearchResult, 4)
	var whole struct {
		MediaContainer struct {
			SearchResult []json.RawMessage `json:"SearchResult"`
		} `json:"MediaContainer"`
	}
	require.NoError(t, json.Unmarshal(body, &whole))
	got := whole.MediaContainer.SearchResult
	assert.JSONEq(t, cloudTitle(t, prophecy), string(got[2]), "a title is the cloud's own, score and all")
	assert.JSONEq(t, cloudTitle(t, partThree), string(got[3]))
	assert.Contains(t, string(got[3]), `"source":"provider://tv.plex.provider.discover"`, "which is what has the app open Plex's own page for it")
	assert.Contains(t, string(body), `"thumb":"/library/metadata/1/thumb/1?a=1&b=2"`, "Plex's own rows are as Plex wrote them")

	// Plex was asked the search as it came, and then which of the three
	// the answer does not list the library holds, as the caller.
	require.Len(t, r.plex.searches, 1)
	assert.Equal(t, asMember(asked), r.plex.searches[0].URL.RequestURI())
	require.Len(t, r.plex.alls, 1)
	q := r.plex.alls[0].URL.Query()
	assert.Equal(t, strings.Join([]string{dune1984, prophecy, partThree}, ","), q.Get("guid"))
	assert.Equal(t, memberToken, q.Get("X-Plex-Token"), "the library is asked as the caller: what is held is what the caller may see")
	assert.Equal(t, "a-clients-identifier", q.Get("X-Plex-Client-Identifier"))
	assert.Equal(t, "application/json", r.plex.alls[0].Header.Get("Accept"))

	assert.EqualValues(t, 1, r.counted(t, "Chrome", "library", plexsearch.ResultAdded))
	added, err := testutil.GatherAndCount(r.reg, "clusterplex_search_titles_added_total")
	require.NoError(t, err)
	assert.Equal(t, 1, added)
}

// The cloud is asked the words and the language, and nothing else of the
// caller: no token, no client identifier, no address.
func TestNothingOfTheCallerGoesToTheCloud(t *testing.T) {
	r := newRig(t, false)
	req := search(asMember(asked), map[string]string{
		"X-Plex-Token": memberToken, "X-Plex-Client-Identifier": "a-clients-identifier", "X-Plex-Language": "de",
		"Cookie": "a=cookie", "Authorization": "Bearer something", "User-Agent": "A Plex app", "X-Forwarded-For": "192.0.2.7",
		"X-Plex-Device-Name": "Someone's phone",
	})
	_, claimed := r.search.Divert(context.Background(), req)
	require.True(t, claimed)

	require.Len(t, r.cloud.dumps, 1)
	dump := r.cloud.dumps[0]
	for _, secret := range []string{memberToken, "a-clients-identifier", "cookie", "Bearer", "A Plex app", "192.0.2.7", "Someone", "Chrome", "Plex Web"} {
		assert.NotContains(t, dump, secret)
	}
	asked, err := http.ReadRequest(bufio.NewReader(strings.NewReader(dump)))
	require.NoError(t, err)
	assert.Equal(t, "/library/search", asked.URL.Path)
	assert.Equal(t, map[string][]string{
		"query": {"dune"}, "limit": {"10"}, "searchTypes": {"movies,tv"}, "searchProviders": {"discover"}, "includeMetadata": {"1"},
	}, map[string][]string(asked.URL.Query()))
	var names []string
	for name := range asked.Header {
		names = append(names, name)
	}
	slices.Sort(names)
	assert.Equal(t, []string{"Accept", "Accept-Encoding", "User-Agent", "X-Plex-Language"}, names, "and Go's own user agent")
	assert.Equal(t, "de", asked.Header.Get("X-Plex-Language"))
}

// The owner's app asks the cloud itself: a search with the server's own
// token goes to Plex as it came, and the cloud is not asked.
func TestTheOwnersSearchIsLeftToPlex(t *testing.T) {
	for name, req := range map[string]*http.Request{
		"in the query": search(asked+"&X-Plex-Token="+ownerToken+"&X-Plex-Platform=tvOS", nil),
		"in a header":  search(asked, map[string]string{"X-Plex-Token": ownerToken, "X-Plex-Platform": "tvOS"}),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, false)
			resp, claimed := r.search.Divert(context.Background(), req)
			require.False(t, claimed)
			require.Nil(t, resp)
			assert.Zero(t, r.cloud.times())
			assert.Empty(t, r.plex.searches, "the request itself goes on to Plex: the divert asked nothing")
			assert.EqualValues(t, 1, r.counted(t, "tvOS", "library", plexsearch.ResultOwner))
		})
	}
}

// In observe mode every search goes to Plex as it came and is counted, by
// the route asked: which apps ask which is what the mode is for.
func TestObserveClaimsNothing(t *testing.T) {
	r := newRig(t, true)
	for _, uri := range []string{asMember(asked), "/hubs/search?query=dune&limit=10&X-Plex-Platform=iOS&X-Plex-Token=" + memberToken} {
		resp, claimed := r.search.Divert(context.Background(), search(uri, nil))
		require.False(t, claimed)
		require.Nil(t, resp)
	}
	assert.Zero(t, r.cloud.times())
	assert.Empty(t, r.plex.searches)
	assert.EqualValues(t, 1, r.counted(t, "Chrome", "library", plexsearch.ResultObserved))
	assert.EqualValues(t, 1, r.counted(t, "iOS", "hubs", plexsearch.ResultObserved))
}

// A search the divert cannot add to goes to Plex as it came, and the cloud
// is not asked.
func TestASearchThatCannotBeAddedToIsLeftToPlex(t *testing.T) {
	member := "&X-Plex-Token=" + memberToken
	for _, tc := range []struct {
		name, method, uri, accept, result string
		header                            map[string]string
		route                             string
	}{
		{name: "asked in XML", uri: asked + member, accept: "application/xml", result: plexsearch.ResultNotJSON},
		{name: "no Accept at all", uri: asked + member, accept: "", result: plexsearch.ResultNotJSON},
		{name: "no words", uri: "/library/search?query=%20&searchTypes=movies,tv" + member, result: plexsearch.ResultNotTitles},
		{name: "music and people alone", uri: "/library/search?query=dune&searchTypes=music,people" + member, result: plexsearch.ResultNotTitles},
		{name: "no types named", uri: "/library/search?query=dune" + member, result: plexsearch.ResultNotTitles},
		{name: "an app that draws library rows alone", uri: askedByIOS + member, result: plexsearch.ResultLibraryOnly},
		{name: "external media asked for as 0", uri: "/library/search?query=dune&searchTypes=movies,tv&includeExternalMedia=0" + member, result: plexsearch.ResultLibraryOnly},
		{name: "a page, in the query", uri: asked + member + "&X-Plex-Container-Start=10&X-Plex-Container-Size=10", result: plexsearch.ResultPaged},
		{name: "a page, in a header", uri: asked + member, header: map[string]string{"X-Plex-Container-Size": "10"}, result: plexsearch.ResultPaged},
		{name: "the older search", uri: "/hubs/search?query=dune&limit=10" + member, result: plexsearch.ResultObserved, route: "hubs"},
		{name: "not a GET", method: http.MethodPost, uri: asked + member},
		{name: "the guide's search", uri: "/tv.plex.providers.epg.xmltv:130" + asked + member},
		{name: "another path", uri: "/library/searches?query=dune&searchTypes=movies" + member},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, false)
			req := search(tc.uri, tc.header)
			if tc.method != "" {
				req.Method = tc.method
			}
			if tc.accept != "" || tc.name == "no Accept at all" {
				req.Header.Del("Accept")
				if tc.accept != "" {
					req.Header.Set("Accept", tc.accept)
				}
			}
			resp, claimed := r.search.Divert(context.Background(), req)
			require.False(t, claimed)
			require.Nil(t, resp)
			assert.Zero(t, r.cloud.times())
			assert.Empty(t, r.plex.searches)
			route := tc.route
			if route == "" {
				route = "library"
			}
			if tc.result != "" {
				assert.EqualValues(t, 1, r.counted(t, "none", route, tc.result))
			} else {
				n, err := testutil.GatherAndCount(r.reg, "clusterplex_search_requests_total")
				require.NoError(t, err)
				assert.Zero(t, n, "a request that is no search is not counted")
			}
		})
	}
}

// When anything is in doubt the answer is Plex's, byte for byte: a search
// is never worse for the cloud's part in it.
func TestTheAnswerIsPlexsWhenInDoubt(t *testing.T) {
	plain := func(t *testing.T) []byte {
		t.Helper()
		r := newRig(t, false)
		r.plex.listed = []string{dune2021}
		rec := httptest.NewRecorder()
		r.plex.ServeHTTP(rec, search(asMember(asked), nil))
		return rec.Body.Bytes()
	}
	for _, tc := range []struct {
		name   string
		set    func(r *rig)
		result string
		xml    bool
	}{
		{name: "the cloud fails", set: func(r *rig) { r.cloud.status = http.StatusBadGateway }, result: plexsearch.ResultCloudFailed},
		{name: "the cloud answers something else", set: func(r *rig) { r.cloud.body = []byte(`<html>maintenance</html>`) }, result: plexsearch.ResultCloudFailed},
		{name: "the cloud answers no container", set: func(r *rig) { r.cloud.body = []byte(`{"error":"x"}`) }, result: plexsearch.ResultCloudFailed},
		{name: "the library cannot be asked", set: func(r *rig) { r.plex.allStatus = http.StatusInternalServerError }, result: plexsearch.ResultCheckFailed},
		{name: "the library holds them all", set: func(r *rig) { r.plex.held = []string{dune1984, prophecy, partThree} }, result: plexsearch.ResultNone},
		{name: "the cloud knows no title", set: func(r *rig) {
			r.cloud.body = []byte(`{"MediaContainer":{"size":0,"SearchResults":[]}}`)
		}, result: plexsearch.ResultNone},
		{name: "Plex answers in XML", set: func(r *rig) { r.plex.xml = true }, result: plexsearch.ResultNotJSON, xml: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, false)
			r.plex.listed = []string{dune2021}
			tc.set(r)
			resp, claimed := r.search.Divert(context.Background(), search(asMember(asked), nil))
			require.True(t, claimed, "Plex was asked on the caller's behalf, so its answer is the caller's")
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			if tc.xml {
				assert.Equal(t, `<MediaContainer size="0"></MediaContainer>`, string(body))
				assert.Equal(t, "text/xml;charset=utf-8", resp.Header.Get("Content-Type"))
			} else {
				assert.Equal(t, string(plain(t)), string(body))
			}
			assert.EqualValues(t, 1, r.counted(t, "Chrome", "library", tc.result))
		})
	}
}

// What the cloud lists that is no title is not added: a group that is not
// its titles', a person, an episode, and a title with no Plex guid.
func TestOnlyTheCloudsMoviesAndShowsAreAdded(t *testing.T) {
	r := newRig(t, false)
	r.cloud.body = []byte(`{"MediaContainer":{"SearchResults":[
	 {"id":"people","SearchResult":[{"score":1,"Metadata":{"guid":"plex://movie/aaaa","type":"movie","title":"In the people group"}}]},
	 {"id":"external","SearchResult":[
	  {"score":1,"Directory":{"type":"person","tag":"Someone"}},
	  {"score":1,"Metadata":{"guid":"plex://person/bbbb","type":"person","title":"A person"}},
	  {"score":1,"Metadata":{"guid":"plex://episode/cccc","type":"episode","title":"An episode"}},
	  {"score":1,"Metadata":{"guid":"tv.plex.agents.none://1","type":"movie","title":"No Plex guid"}},
	  {"score":0.9,"Metadata":{"guid":"plex://movie/dddd","type":"movie","title":"A film"}},
	  {"score":0.8,"Metadata":{"guid":"plex://movie/dddd","type":"movie","title":"The same film again"}},
	  {"score":0.7,"Metadata":{"guid":"plex://show/eeee","type":"show","title":"A show"}}
	 ]}]}}`)
	resp, claimed := r.search.Divert(context.Background(), search(asMember(asked), nil))
	require.True(t, claimed)
	a, _ := read(t, resp)
	assert.Equal(t, []string{"plex://movie/dddd", "plex://show/eeee"}, guids(t, a))
}

// An app asks the same words again when its user opens the full results:
// the cloud is asked once for them within a minute, whatever their case,
// and again in another language, for other types, and when it had failed.
func TestTheCloudIsAskedOnceForTheSameWords(t *testing.T) {
	r := newRig(t, false)
	now := time.Now()
	r.search.SetClock(func() time.Time { return now })
	ask := func(uri string, header map[string]string) {
		t.Helper()
		_, claimed := r.search.Divert(context.Background(), search(uri+"&X-Plex-Token="+memberToken, header))
		require.True(t, claimed)
	}
	const dune = "/library/search?query=dune&searchTypes=movies,tv&includeExternalMedia=1"
	ask(dune, nil)
	ask("/library/search?query=DUNE&searchTypes=tv,people,movies&includeExternalMedia=1", nil)
	assert.Equal(t, 1, r.cloud.times())
	ask(dune, map[string]string{"X-Plex-Language": "de"})
	assert.Equal(t, 2, r.cloud.times(), "another language is another answer")
	ask("/library/search?query=dune&searchTypes=movies&includeExternalMedia=1", nil)
	assert.Equal(t, 3, r.cloud.times(), "and so are other types")
	assert.True(t, strings.HasSuffix(r.cloud.asked[2], "&searchTypes=movies"), "the cloud is asked for the types the search asks for: %s", r.cloud.asked[2])

	now = now.Add(plexsearch.CacheFor + time.Second)
	ask(dune, nil)
	assert.Equal(t, 4, r.cloud.times(), "an answer is kept a minute")

	r.cloud.status = http.StatusServiceUnavailable
	ask("/library/search?query=arrival&searchTypes=movies,tv&includeExternalMedia=1", nil)
	r.cloud.status = 0
	ask("/library/search?query=arrival&searchTypes=movies,tv&includeExternalMedia=1", nil)
	assert.Equal(t, 6, r.cloud.times(), "a failure is not kept")
}

// A cloud that fails three searches in a row is taken to be down: for half
// a minute a search is answered at once with Plex's answer and the cloud is
// not asked, so that no search waits for a cloud that is not there. Then it
// is asked again, and one answer counts it up.
func TestACloudThatKeepsFailingIsLeftAloneForAWhile(t *testing.T) {
	r := newRig(t, false)
	now := time.Now()
	r.search.SetClock(func() time.Time { return now })
	n := 0
	ask := func() {
		t.Helper()
		n++
		uri := "/library/search?searchTypes=movies,tv&includeExternalMedia=1&query=words" + strings.Repeat("x", n) + "&X-Plex-Token=" + memberToken
		_, claimed := r.search.Divert(context.Background(), search(uri, nil))
		require.True(t, claimed)
	}
	r.cloud.status = http.StatusBadGateway
	for range plexsearch.DownAfter {
		ask()
	}
	require.Equal(t, plexsearch.DownAfter, r.cloud.times())
	ask()
	ask()
	assert.Equal(t, plexsearch.DownAfter, r.cloud.times(), "the cloud is not asked while it is taken to be down")
	assert.EqualValues(t, plexsearch.DownAfter+2, r.counted(t, "none", "library", plexsearch.ResultCloudFailed))

	r.cloud.status = 0
	now = now.Add(plexsearch.DownFor + time.Second)
	ask()
	assert.Equal(t, plexsearch.DownAfter+1, r.cloud.times(), "and is asked again after half a minute")
	assert.EqualValues(t, 1, r.counted(t, "none", "library", plexsearch.ResultAdded))

	// Two failures and an answer between them are not three in a row.
	r.cloud.status = http.StatusBadGateway
	ask()
	ask()
	r.cloud.status = 0
	ask()
	r.cloud.status = http.StatusBadGateway
	ask()
	ask()
	r.cloud.status = 0
	before := r.cloud.times()
	ask()
	assert.Equal(t, before+1, r.cloud.times(), "an answer starts the count again")
}

// The answer travels under Plex's own headers, which a browser app needs,
// but those that describe the body Plex sent; and it is compressed for a
// client that asks.
func TestTheAnswerKeepsPlexsHeadersAndIsCompressedWhenAsked(t *testing.T) {
	r := newRig(t, false)
	r.plex.listed = []string{dune2021}
	resp, claimed := r.search.Divert(context.Background(), search(asMember(asked), map[string]string{"Accept-Encoding": "gzip, deflate, br", "Origin": "https://app.plex.tv"}))
	require.True(t, claimed)
	assert.Equal(t, "https://app.plex.tv", resp.Header.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	assert.Equal(t, "1.0", resp.Header.Get("X-Plex-Protocol"))
	assert.Empty(t, resp.Header.Get("Etag"), "the body is no longer the one Plex's validator names")
	assert.Empty(t, resp.Header.Get("X-Plex-Content-Original-Length"), "nor the one whose lengths Plex gave")
	assert.Empty(t, resp.Header.Get("X-Plex-Content-Compressed-Length"))
	assert.Empty(t, resp.Header.Get("Content-Length"), "the proxy writes the length of what it sends")
	require.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
	assert.Equal(t, "Accept-Encoding", resp.Header.Get("Vary"))
	zr, err := gzip.NewReader(resp.Body)
	require.NoError(t, err)
	body, err := io.ReadAll(zr)
	require.NoError(t, err)
	var a answered
	require.NoError(t, json.Unmarshal(body, &a))
	assert.Equal(t, []string{dune2021, dune1984, prophecy, partThree}, guids(t, a))
	assert.Empty(t, r.plex.searches[0].Header.Get("Accept-Encoding"), "Plex is asked for a plain body, not the client's br")
}

// A TLS client's search is asked of Plex over TLS, under the host the
// client named.
func TestATLSClientsSearchIsAskedOfPlexOverTLS(t *testing.T) {
	stub := &plexStub{listed: []string{dune2021}}
	var hosts []string
	plex := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts = append(hosts, r.Host)
		stub.ServeHTTP(w, r)
	}))
	t.Cleanup(plex.Close)
	fixture, err := os.ReadFile("testdata/cloud.json")
	require.NoError(t, err)
	cloud := httptest.NewServer(&cloudStub{body: fixture})
	t.Cleanup(cloud.Close)
	s, err := plexsearch.New(plexsearch.Config{
		Plex: strings.TrimPrefix(plex.URL, "https://"), Cloud: cloud.URL, Who: who,
		Rule: func() plexsearch.Rule { return plexsearch.Rule{Add: true} }, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)

	req := search(asMember(asked), nil)
	req.Host = "a-hash.plex.direct:32400"
	req.TLS = &tls.ConnectionState{}
	resp, claimed := s.Divert(context.Background(), req)
	require.True(t, claimed)
	a, _ := read(t, resp)
	assert.Equal(t, []string{dune2021, dune1984, prophecy, partThree}, guids(t, a))
	assert.Equal(t, []string{"a-hash.plex.direct:32400", "a-hash.plex.direct:32400"}, hosts)
}

// When Plex does not answer the search asked on the caller's behalf, the
// caller's own request goes on to it: what Plex says to that is its own.
func TestPlexFailingLeavesTheRequestToPlex(t *testing.T) {
	r := newRig(t, false)
	r.plex.searchStatus = http.StatusUnauthorized
	resp, claimed := r.search.Divert(context.Background(), search(asMember(asked), nil))
	require.False(t, claimed)
	require.Nil(t, resp)
	assert.EqualValues(t, 1, r.counted(t, "Chrome", "library", plexsearch.ResultPlexFailed))
}

// A Search is not made without a logger. With no rule nothing is added; and
// with no directory of accounts and no server token to tell the owner by,
// the rule for everyone leaves no search out and the managed rule leaves
// every one.
func TestNewRefusesNoLoggerAndNeedsNeitherDirectoryNorOwner(t *testing.T) {
	_, err := plexsearch.New(plexsearch.Config{Plex: "127.0.0.1:1"})
	require.Error(t, err)

	r := newRig(t, false)
	for name, tc := range map[string]struct {
		rule    func() plexsearch.Rule
		claimed bool
	}{
		"no rule":  {nil, false},
		"everyone": {func() plexsearch.Rule { return plexsearch.Rule{Add: true, Everyone: true} }, true},
		"managed":  {func() plexsearch.Rule { return plexsearch.Rule{Add: true} }, false},
	} {
		s, err := plexsearch.New(plexsearch.Config{
			Plex: r.target, Cloud: "http://" + r.target + "/nowhere", Rule: tc.rule,
			Owner: func() string { return "" }, Logger: slog.New(slog.DiscardHandler),
		})
		require.NoError(t, err)
		_, claimed := s.Divert(context.Background(), search(asked, nil))
		assert.Equal(t, tc.claimed, claimed, name)
	}
}

// Who gains the cloud's titles. By the rule as it is unless said otherwise,
// the managed accounts of the owner's Plex Home alone, one under a
// restriction profile among them: not the owner, whose devices each send a
// token of their own; not a friend, whose app asks the cloud itself; and
// not an account nobody knows. The rule can take in everyone but the owner;
// an account nobody knows still gains nothing, since what it may be shown
// is not known either.
func TestWhoGainsTheTitles(t *testing.T) {
	managed := plexsearch.Rule{Add: true}
	everyone := plexsearch.Rule{Add: true, Everyone: true}
	for _, tc := range []struct {
		name, token string
		rule        plexsearch.Rule
		left        string
	}{
		{"a managed member", memberToken, managed, ""},
		{"a managed member under a restriction profile", kidToken, managed, ""},
		{"the owner, by the server's token", ownerToken, managed, plexsearch.ResultOwner},
		{"the owner, by a device's token", deviceToken, managed, plexsearch.ResultOwner},
		{"a friend", friendToken, managed, plexsearch.ResultNotManaged},
		{"a token nobody knows", "one-never-listed", managed, plexsearch.ResultUnknown},
		{"no token", "", managed, plexsearch.ResultUnknown},

		{"a friend, everyone", friendToken, everyone, ""},
		{"a managed member, everyone", memberToken, everyone, ""},
		{"a token nobody knows, everyone", "one-never-listed", everyone, plexsearch.ResultUnknown},
		{"no token, everyone", "", everyone, plexsearch.ResultUnknown},
		{"the owner's device, everyone", deviceToken, everyone, plexsearch.ResultOwner},
		{"the server's token, everyone", ownerToken, everyone, plexsearch.ResultOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, false)
			r.rule = tc.rule
			resp, claimed := r.search.Divert(context.Background(), search(asked, map[string]string{"X-Plex-Token": tc.token, "X-Plex-Platform": "tvOS"}))
			if tc.left != "" {
				require.False(t, claimed)
				require.Nil(t, resp)
				assert.Zero(t, r.cloud.times(), "the cloud is not asked for a search that gains nothing")
				assert.Empty(t, r.cloud.paged())
				assert.Empty(t, r.plex.searches)
				assert.EqualValues(t, 1, r.counted(t, "tvOS", "library", tc.left))
				return
			}
			require.True(t, claimed, "the search is the proxy's to answer")
			if tc.token == kidToken {
				// What the profile is shown of it is another test's.
				return
			}
			a, _ := read(t, resp)
			assert.Equal(t, []string{dune1984, dune2021, prophecy, partThree}, guids(t, a))
			assert.Empty(t, r.cloud.paged(), "no title's page is asked for an account no rating limits")
			assert.EqualValues(t, 1, r.counted(t, "tvOS", "library", plexsearch.ResultAdded))
		})
	}
}

// An account is shown of the cloud what its share lets it be shown of the
// library. Under the Younger Kid restriction profile, as plex.tv writes it,
// a search gains the two shows the cloud rates TV-Y: not the show it rates
// TV-MA, and not the film it gives no rating, as Plex shows that account no
// title of the library's without one. Each title's rating is read from the
// cloud's page of it, asked with nothing of the caller and no parameter.
func TestAnAccountIsShownWhatItsShareAllows(t *testing.T) {
	fixture, err := os.ReadFile("testdata/cloud-bluey.json")
	require.NoError(t, err)
	ask := func(t *testing.T, r *rig, uri, token string) []string {
		t.Helper()
		resp, claimed := r.search.Divert(context.Background(), search(uri, map[string]string{
			"X-Plex-Token": token, "X-Plex-Client-Identifier": "a-clients-identifier", "X-Plex-Platform": "tvOS",
		}))
		require.True(t, claimed)
		a, _ := read(t, resp)
		return guids(t, a)
	}

	t.Run("the Younger Kid profile", func(t *testing.T) {
		r := newRig(t, false)
		r.cloud.body = fixture
		assert.Equal(t, []string{bluey, blueyMinis}, ask(t, r, askedForBluey, kidToken))
		assert.EqualValues(t, 1, r.counted(t, "tvOS", "library", plexsearch.ResultAdded))
		assert.EqualValues(t, 1, r.withheld(t, plexsearch.WithheldRating), "the show rated TV-MA")
		assert.EqualValues(t, 1, r.withheld(t, plexsearch.WithheldUnrated), "the film with no rating")
		assert.Equal(t, []string{"5d9c08344eefaa001f5d81cd", "5d9c090e705e7a001e6e94d8", "667091302f902432f52bd596", "6762b9c5a837f69ad3438f79"}, r.cloud.paged())
		for _, dump := range r.cloud.dumps {
			for _, secret := range []string{kidToken, "a-clients-identifier", "tvOS", "X-Plex-"} {
				assert.NotContains(t, dump, secret)
			}
			if strings.HasPrefix(dump, "GET /library/metadata/") {
				assert.NotContains(t, strings.SplitN(dump, "\r\n", 2)[0], "?", "a title's page is asked with no parameter")
			}
		}

		// Of the search for "dune" the profile is shown nothing: three films
		// rated PG-13 and a show rated TV-MA. The answer is Plex's own.
		fixture, err := os.ReadFile("testdata/cloud.json")
		require.NoError(t, err)
		r.cloud.set(func() { r.cloud.body = fixture })
		r.plex.listed = []string{dune2021}
		assert.Equal(t, []string{dune2021}, ask(t, r, asked, kidToken))
		assert.EqualValues(t, 1, r.counted(t, "tvOS", "library", plexsearch.ResultNone))
		assert.EqualValues(t, 4, r.withheld(t, plexsearch.WithheldRating), "one before, and the two films the library lacks and the show")
	})

	t.Run("a member with no rating limit is shown every title, and no page is asked", func(t *testing.T) {
		r := newRig(t, false)
		r.cloud.body = fixture
		assert.Equal(t, []string{bluey, blueyMovie, blueyMinis, blueMountain}, ask(t, r, askedForBluey, memberToken))
		assert.Empty(t, r.cloud.paged())
		assert.Zero(t, r.withheld(t, plexsearch.WithheldRating)+r.withheld(t, plexsearch.WithheldUnrated)+r.withheld(t, plexsearch.WithheldUnread)+r.withheld(t, plexsearch.WithheldLabel))
	})

	t.Run("a share's own filter holds for its kind of title alone", func(t *testing.T) {
		// Films rated R or PG-13 are left out of this share; shows are not
		// limited. Of "dune" it gains the show and no film, and only the
		// films' pages are asked.
		r := newRig(t, false)
		assert.Equal(t, []string{prophecy}, ask(t, r, asked, teenToken))
		assert.Equal(t, []string{"5d7768273c3c2a001fbcb51a", "5d776cac47dd6e001f6ee059", "65d514b7e0e20b8c84ece2f6"}, r.cloud.paged())
		assert.EqualValues(t, 3, r.withheld(t, plexsearch.WithheldRating))

		// A rating left out hides the titles that carry it and no other: the
		// film with no rating is shown, as the library's own would be.
		r.cloud.set(func() { r.cloud.body = fixture })
		assert.Equal(t, []string{bluey, blueyMovie, blueyMinis, blueMountain}, ask(t, r, askedForBluey, teenToken))
	})

	t.Run("under ratings left out, a title whose rating the cloud does not give is not shown", func(t *testing.T) {
		// The film may be rated R: a rating that is not known is not the
		// same as no rating. The shows, which this share does not limit,
		// are shown, and their pages are not asked.
		r := newRig(t, false)
		r.cloud.body = fixture
		r.cloud.pageStatus = http.StatusUnauthorized
		assert.Equal(t, []string{bluey, blueyMinis, blueMountain}, ask(t, r, askedForBluey, teenToken))
		assert.Equal(t, []string{"6762b9c5a837f69ad3438f79"}, r.cloud.paged())
		assert.EqualValues(t, 1, r.withheld(t, plexsearch.WithheldUnread))
	})

	t.Run("a share that shows only what carries a label gains no title of that kind", func(t *testing.T) {
		// Films need a label; shows rated TV-MA are left out.
		r := newRig(t, false)
		assert.Empty(t, ask(t, r, asked, labelToken), "three films with no label, and a show rated TV-MA")
		assert.EqualValues(t, 3, r.withheld(t, plexsearch.WithheldLabel))
		assert.EqualValues(t, 1, r.withheld(t, plexsearch.WithheldRating))
		assert.Equal(t, []string{"5e161279168f3f001e447a5c"}, r.cloud.paged(), "a film's rating would change nothing")
	})
}

// A title's rating is kept a day, and that it has none an hour: the cloud's
// page of a title is asked once for all the searches that list it.
func TestATitlesRatingIsKept(t *testing.T) {
	fixture, err := os.ReadFile("testdata/cloud-bluey.json")
	require.NoError(t, err)
	r := newRig(t, false)
	r.cloud.body = fixture
	now := time.Now()
	var mu sync.Mutex
	r.search.SetClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	ask := func(words string) {
		t.Helper()
		resp, claimed := r.search.Divert(context.Background(), search("/library/search?query="+words+"&searchTypes=movies,tv&includeExternalMedia=1", map[string]string{"X-Plex-Token": kidToken}))
		require.True(t, claimed)
		a, _ := read(t, resp)
		require.Equal(t, []string{bluey, blueyMinis}, guids(t, a))
	}
	ask("bluey")
	ask("blue")
	assert.Len(t, r.cloud.paged(), 4, "four titles, each asked once")

	mu.Lock()
	now = now.Add(plexsearch.UnratedFor + time.Second)
	mu.Unlock()
	ask("blu")
	assert.Equal(t, []string{"6762b9c5a837f69ad3438f79"}, r.cloud.paged()[4:], "the film with no rating is asked again after an hour")

	mu.Lock()
	now = now.Add(plexsearch.RatingFor)
	mu.Unlock()
	ask("bl")
	assert.Len(t, r.cloud.paged(), 9, "and every title after a day")
}

// A rating that cannot be read withholds the title: a search is never
// answered with a title that may be one the account is not to be shown, and
// never fails for it. The cloud's page is believed only when it is that
// title's. A failure is not kept, so the next search asks again; a page the
// cloud gives to an account alone (401, as it answers for the titles it has
// no public page of) is not asked for again within the hour.
func TestARatingThatCannotBeReadWithholdsTheTitle(t *testing.T) {
	fixture, err := os.ReadFile("testdata/cloud-bluey.json")
	require.NoError(t, err)
	another, err := os.ReadFile("testdata/titles/5d9c090e705e7a001e6e94d8.json")
	require.NoError(t, err)
	for name, set := range map[string]func(c *cloudStub){
		"the cloud refuses the page":         func(c *cloudStub) { c.pageStatus = http.StatusUnauthorized },
		"the cloud fails":                    func(c *cloudStub) { c.pageStatus = http.StatusBadGateway },
		"the page is not a title's":          func(c *cloudStub) { c.pageBody = []byte(`{"MediaContainer":{"size":0}}`) },
		"the page is another title's, rated": func(c *cloudStub) { c.pageBody = another },
		"the page is not JSON":               func(c *cloudStub) { c.pageBody = []byte("<html>") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, false)
			r.cloud.body = fixture
			r.plex.listed = []string{blueyMinis}
			set(r.cloud)
			now := time.Now()
			var mu sync.Mutex
			r.search.SetClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
			ask := func() []string {
				resp, claimed := r.search.Divert(context.Background(), search(askedForBluey, map[string]string{"X-Plex-Token": kidToken}))
				require.True(t, claimed)
				require.Equal(t, http.StatusOK, resp.StatusCode)
				a, _ := read(t, resp)
				return guids(t, a)
			}
			want := []string{blueyMinis}
			if name == "the page is another title's, rated" {
				// That page is the first show's own, and is believed for it.
				want = []string{blueyMinis, bluey}
			}
			assert.Equal(t, want, ask(), "Plex's own answer, and nothing whose rating was not read")
			assert.Positive(t, r.withheld(t, plexsearch.WithheldUnread))
			assert.Zero(t, r.withheld(t, plexsearch.WithheldUnrated)+r.withheld(t, plexsearch.WithheldRating))

			r.cloud.set(func() { r.cloud.pageStatus, r.cloud.pageBody = 0, nil })
			if name == "the cloud refuses the page" {
				// A refusal is the cloud's answer, kept an hour.
				asked := len(r.cloud.paged())
				assert.Equal(t, want, ask())
				assert.Len(t, r.cloud.paged(), asked, "no page is asked for again")
				mu.Lock()
				now = now.Add(plexsearch.UnratedFor + time.Second)
				mu.Unlock()
			}
			// What could not be read is not kept: the next search asks again.
			assert.Equal(t, []string{blueyMinis, bluey}, ask())
		})
	}
}

// The rule is read at each search: what the config file says now is what
// the next search meets, with no restart of the manager, and so of Plex.
func TestTheRuleIsReadAtEachSearch(t *testing.T) {
	r := newRig(t, false)
	ask := func(token string) bool {
		_, claimed := r.search.Divert(context.Background(), search(asked, map[string]string{"X-Plex-Token": token}))
		return claimed
	}
	require.True(t, ask(memberToken))
	require.False(t, ask(friendToken))

	r.rule.Everyone = true
	require.True(t, ask(friendToken))

	r.rule = plexsearch.Rule{}
	require.False(t, ask(memberToken), "and add is switched off the same way")
	assert.EqualValues(t, 1, r.counted(t, "none", "library", plexsearch.ResultObserved))
}

// Through the proxy, as the manager wires it: a member's search read off
// the wire is answered with the cloud's titles, and the older search goes
// to Plex untouched.
func TestASearchThroughTheProxy(t *testing.T) {
	r := newRig(t, false)
	r.plex.listed = []string{dune2021}
	p := &proxy.TCP{Logger: slog.New(slog.DiscardHandler), Listen: "127.0.0.1:0", Target: r.target, Divert: r.search.Divert}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	addr, err := p.Start(ctx)
	require.NoError(t, err)

	wire := func(raw string) (*http.Response, []byte) {
		t.Helper()
		conn, err := net.Dial("tcp", addr.String())
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_, err = conn.Write([]byte(raw))
		require.NoError(t, err)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp, body
	}

	resp, body := wire("GET " + asked + " HTTP/1.1\r\nHost: plex\r\nAccept: application/json\r\nX-Plex-Token: " + memberToken + "\r\nX-Plex-Platform: tvOS\r\n\r\n")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var a answered
	require.NoError(t, json.Unmarshal(body, &a), string(body))
	assert.Equal(t, []string{dune2021, dune1984, prophecy, partThree}, guids(t, a))
	assert.Equal(t, "https://app.plex.tv", resp.Header.Get("Access-Control-Allow-Origin"))
	assert.EqualValues(t, 1, r.counted(t, "tvOS", "library", plexsearch.ResultAdded))

	resp, _ = wire("GET /hubs/search?query=dune HTTP/1.1\r\nHost: plex\r\nAccept: application/json\r\nX-Plex-Token: " + memberToken + "\r\n\r\n")
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "the stub's own answer: the request reached Plex")
	assert.EqualValues(t, 1, r.counted(t, "none", "hubs", plexsearch.ResultObserved))

	resp, body = wire("GET /tv.plex.providers.epg.xmltv:130" + asked + " HTTP/1.1\r\nHost: plex\r\nAccept: application/json\r\nX-Plex-Token: " + memberToken + "\r\n\r\n")
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "the guide's search is not offered: %s", body)
	assert.Equal(t, 1, r.cloud.times())
}
