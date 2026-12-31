package search_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexsearch "github.com/mediactl/clusterplex/pkg/plex/search"
)

// guidePath is the search of the one Live TV guide testdata/providers.json
// lists. That file and testdata/guide.json are in the shapes the owner's
// server answered a managed member on 2026-12-30 (/media/providers, and the
// guide's own search: a show and an episode airing), every value made up.
const guidePath = "/tv.plex.providers.epg.xmltv:7/library/search"

// guideRig is a rig whose Plex has one Live TV guide, which answers a
// search with two rows, and a library that answers with two.
func guideRig(t *testing.T) (*rig, []json.RawMessage) {
	t.Helper()
	r := newRig(t, false)
	var err error
	r.plex.providers, err = os.ReadFile("testdata/providers.json")
	require.NoError(t, err)
	answer, err := os.ReadFile("testdata/guide.json")
	require.NoError(t, err)
	r.plex.guide = map[string][]byte{guidePath: answer}
	r.plex.listed = []string{"plex://movie/5d776be17a53e9001e732ab9"}
	var doc struct {
		MediaContainer struct {
			SearchResult []json.RawMessage `json:"SearchResult"`
		} `json:"MediaContainer"`
	}
	require.NoError(t, json.Unmarshal(answer, &doc))
	require.Len(t, doc.MediaContainer.SearchResult, 2)
	return r, doc.MediaContainer.SearchResult
}

// asIOS is the client parameters Plex for iOS sends, as headers, with the
// caller's token.
func asIOS(token string) map[string]string {
	return map[string]string{"X-Plex-Token": token, "X-Plex-Platform": "iOS", "X-Plex-Product": "Plex for iOS", "X-Plex-Client-Identifier": "a-phones-identifier"}
}

// plexOwn is what the rig's Plex answers uri itself.
func plexOwn(t *testing.T, r *rig, uri string) []byte {
	t.Helper()
	resp, err := http.Get("http://" + r.target + uri)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return body
}

// guideRows is how many rows of the guide the rig's Search counted added.
func guideRows(t *testing.T, r *rig) float64 {
	t.Helper()
	families, err := r.reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() == "clusterplex_search_guide_rows_added_total" {
			return f.GetMetric()[0].GetCounter().GetValue()
		}
	}
	t.Fatal("the guide rows counter is not registered")
	return 0
}

// results are the rows of a search answer and the size it states.
func results(t *testing.T, body []byte) ([]json.RawMessage, int) {
	t.Helper()
	var doc struct {
		MediaContainer struct {
			Size         int               `json:"size"`
			SearchResult []json.RawMessage `json:"SearchResult"`
		} `json:"MediaContainer"`
	}
	require.NoError(t, json.Unmarshal(body, &doc), "%s", body)
	return doc.MediaContainer.SearchResult, doc.MediaContainer.Size
}

// Plex for iOS asks the library alone for Live TV, and Plex answers nothing
// of its guide there: the search gains the guide's rows, after the answer's
// own and each as Plex wrote it, whoever asks. The guide is asked as the
// caller, for Live TV alone, the same words. (A managed member's gains the
// cloud's titles besides, before the guide's rows: own_test.go.)
func TestAnIOSSearchGainsTheGuidesRows(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		inQuery     bool
	}{
		{name: "the owner", token: ownerToken},
		{name: "one of the owner's devices", token: deviceToken},
		{name: "a friend", token: friendToken},
		{name: "an account plex.tv does not list", token: "a-token-nobody-knows"},
		{name: "client parameters in the query", token: friendToken, inQuery: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, guide := guideRig(t)
			req := search(askedByIOS, asIOS(tc.token))
			if tc.inQuery {
				req = search(askedByIOS+"&X-Plex-Token="+tc.token+"&X-Plex-Platform=iOS&X-Plex-Client-Identifier=a-phones-identifier", nil)
			}
			own, _ := results(t, plexOwn(t, r, askedByIOS))
			r.plex.searches = nil

			resp, claimed := r.search.Divert(context.Background(), req)
			require.True(t, claimed)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			rows, size := results(t, body)
			require.Len(t, rows, len(own)+len(guide))
			assert.Equal(t, len(rows), size)
			for i, row := range own {
				assert.JSONEq(t, string(row), string(rows[i]), "Plex's own row %d", i)
			}
			for i, row := range guide {
				assert.JSONEq(t, string(row), string(rows[len(own)+i]), "the guide's row %d", i)
			}
			assert.Contains(t, string(body), "a-picture.jpg?w=300&h=450", "an address is left as Plex wrote it")

			require.Len(t, r.plex.lists, 1)
			require.Len(t, r.plex.guided, 1)
			asked := r.plex.guided[0]
			assert.Equal(t, guidePath, asked.URL.Path)
			assert.Equal(t, "dune", asked.URL.Query().Get("query"))
			assert.Equal(t, "livetv", asked.URL.Query().Get("searchTypes"))
			assert.Equal(t, "100", asked.URL.Query().Get("limit"))
			for _, as := range []*http.Request{r.plex.lists[0], asked} {
				if tc.inQuery {
					assert.Equal(t, tc.token, as.URL.Query().Get("X-Plex-Token"))
					assert.Equal(t, "a-phones-identifier", as.URL.Query().Get("X-Plex-Client-Identifier"))
				} else {
					assert.Equal(t, tc.token, as.Header.Get("X-Plex-Token"))
					assert.Equal(t, "a-phones-identifier", as.Header.Get("X-Plex-Client-Identifier"))
				}
				assert.Contains(t, as.Header.Get("Accept"), "json")
			}
			assert.Empty(t, r.plex.lists[0].URL.Query().Get("query"), "the list of providers is not asked the words")

			assert.Zero(t, r.cloud.times(), "an account the rule adds no title for is not one the cloud is asked for")
			assert.Empty(t, r.plex.alls)
			assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultGuide))
			assert.EqualValues(t, 2, guideRows(t, r))
		})
	}
}

// The guide's rows are for an app that asks the library for Live TV and the
// guide nowhere else. Any other search is as it was without them: Plex
// lists no provider for it and no guide is asked.
func TestASearchThatDoesNotGainTheGuidesRows(t *testing.T) {
	member := map[string]string{"X-Plex-Token": memberToken}
	with := func(platform string) map[string]string {
		h := asIOS(memberToken)
		h["X-Plex-Platform"] = platform
		return h
	}
	for _, tc := range []struct {
		name, uri string
		header    map[string]string
		noGuide   bool
		claimed   bool
		platform  string
		result    string
	}{
		{name: "an app that names no platform", uri: askedByIOS, header: member, platform: "none", result: plexsearch.ResultLibraryOnly},
		{name: "Plex for Android", uri: askedByIOS, header: with("Android"), platform: "Android", result: plexsearch.ResultLibraryOnly},
		{name: "Plex Web, which asks the guide itself", uri: asMember(asked), claimed: true, platform: "Chrome", result: plexsearch.ResultAdded},
		{name: "the iOS app asking for no Live TV", uri: "/library/search?query=dune&searchTypes=movies%2Ctv&limit=100", header: asIOS(memberToken), claimed: true, platform: "iOS", result: plexsearch.ResultAdded},
		{name: "the rule without the guide", uri: askedByIOS, header: asIOS(memberToken), noGuide: true, claimed: true, platform: "iOS", result: plexsearch.ResultAdded},
		{name: "the owner's iOS app asking for no Live TV", uri: "/library/search?query=dune&searchTypes=movies%2Ctv&limit=100", header: asIOS(ownerToken), platform: "iOS", result: plexsearch.ResultOwner},
		{name: "the rule without the guide, for the owner", uri: askedByIOS, header: asIOS(ownerToken), noGuide: true, platform: "iOS", result: plexsearch.ResultOwner},
		{name: "a page", uri: askedByIOS, header: map[string]string{"X-Plex-Token": memberToken, "X-Plex-Platform": "iOS", "X-Plex-Container-Start": "0", "X-Plex-Container-Size": "20"}, platform: "iOS", result: plexsearch.ResultPaged},
		{name: "no words", uri: strings.Replace(askedByIOS, "query=dune", "query=", 1), header: asIOS(memberToken), platform: "iOS", result: plexsearch.ResultNotTitles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := guideRig(t)
			if tc.noGuide {
				r.rule.Guide = false
			}
			resp, claimed := r.search.Divert(context.Background(), search(tc.uri, tc.header))
			require.Equal(t, tc.claimed, claimed)
			if claimed {
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.NotContains(t, string(body), "A programme of the guide")
			}
			assert.Empty(t, r.plex.lists)
			assert.Empty(t, r.plex.guided)
			assert.EqualValues(t, 1, r.counted(t, tc.platform, "library", tc.result))
			assert.Zero(t, guideRows(t, r))
		})
	}
}

// A guide with nothing to add, or any doubt about it, leaves the answer as
// Plex wrote it, byte for byte: asked as the owner, whose search gains no
// title of the cloud's either.
func TestASearchTheGuideAddsNothingToIsPlexsAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*plexStub)
		// lists and guided are how often Plex was asked its providers and a
		// guide's search.
		lists, guided int
	}{
		{name: "the caller has no guide", set: func(p *plexStub) {
			p.providers = []byte(`{"MediaContainer":{"size":1,"MediaProvider":[{"identifier":"com.plexapp.plugins.library","protocols":"stream","Feature":[{"type":"universalsearch","key":"/library/search"}]}]}}`)
		}, lists: 1},
		{name: "Plex does not list the providers", set: func(p *plexStub) { p.providersStatus = http.StatusUnauthorized }, lists: 1},
		{name: "the list is not one", set: func(p *plexStub) { p.providers = []byte(`<MediaContainer/>`) }, lists: 1},
		{name: "a guide whose search is another server's", set: func(p *plexStub) {
			p.providers = []byte(`{"MediaContainer":{"MediaProvider":[{"protocols":"livetv","Feature":[{"type":"universalsearch","key":"//elsewhere.example/library/search"},{"type":"universalsearch","key":"https://elsewhere.example/library/search"},{"type":"universalsearch","key":"/library/search"}]}]}}`)
		}, lists: 1},
		{name: "the guide refuses the caller", set: func(p *plexStub) { p.guideStatus = http.StatusForbidden }, lists: 1, guided: 1},
		{name: "the guide answers in XML", set: func(p *plexStub) { p.guideXML = true }, lists: 1, guided: 1},
		{name: "the guide knows nothing of the words", set: func(p *plexStub) {
			p.guide[guidePath] = []byte(`{"MediaContainer":{"size":0}}`)
		}, lists: 1, guided: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := guideRig(t)
			tc.set(r.plex)
			own := plexOwn(t, r, askedByIOS)

			resp, claimed := r.search.Divert(context.Background(), search(askedByIOS, asIOS(ownerToken)))
			require.True(t, claimed)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, string(own), string(body))
			assert.Len(t, r.plex.lists, tc.lists)
			assert.Len(t, r.plex.guided, tc.guided)
			assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultGuideNone))
			assert.Zero(t, guideRows(t, r))
		})
	}
}

// A search that gains the cloud's titles too has them before the guide's
// rows, and is counted by what became of the titles.
func TestTheGuidesRowsGoAfterTheCloudsTitles(t *testing.T) {
	r, guide := guideRig(t)
	uri := askedByIOS + "&includeExternalMedia=1"
	own, _ := results(t, plexOwn(t, r, uri))
	resp, claimed := r.search.Divert(context.Background(), search(uri, asIOS(memberToken)))
	require.True(t, claimed)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	rows, size := results(t, body)
	require.Greater(t, len(rows), len(own)+len(guide), "the cloud's titles are there")
	assert.Equal(t, len(rows), size)
	for i, row := range guide {
		assert.JSONEq(t, string(row), string(rows[len(rows)-len(guide)+i]))
	}
	for i, row := range own {
		assert.JSONEq(t, string(row), string(rows[i]))
	}
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultAdded))
	assert.EqualValues(t, 2, guideRows(t, r))
}

// What the log keeps of a search asked of the guides, at debug: whose it
// was, how many letters and how many rows, so that an app's search that
// gained nothing of the guide can be told from one that was never asked.
// Never the words, and never a token.
func TestTheLogSaysWhoseSearchTheGuidesWereAsked(t *testing.T) {
	for _, tc := range []struct {
		name, token, caller string
		rows                int
		none                bool
	}{
		{name: "the owner", token: ownerToken, caller: "owner", rows: 2},
		{name: "one of the owner's devices", token: deviceToken, caller: "owner", rows: 2},
		{name: "a managed member", token: memberToken, caller: "managed", rows: 2},
		{name: "a friend", token: friendToken, caller: "not_managed", rows: 2},
		{name: "an account plex.tv does not list", token: "a-token-nobody-knows", caller: "unknown", rows: 2},
		{name: "a caller Plex lists no guide", token: ownerToken, caller: "owner", none: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := guideRig(t)
			if tc.none {
				r.plex.providers = nil
			}
			_, claimed := r.search.Divert(context.Background(), search(askedByIOS, asIOS(tc.token)))
			require.True(t, claimed)

			var lines []map[string]any
			for line := range strings.SplitSeq(strings.TrimSpace(r.logged.String()), "\n") {
				var entry map[string]any
				require.NoError(t, json.Unmarshal([]byte(line), &entry), line)
				if entry["msg"] == "the Live TV guides were asked a search" {
					lines = append(lines, entry)
				}
			}
			require.Len(t, lines, 1)
			assert.Equal(t, tc.caller, lines[0]["caller"])
			assert.Equal(t, "iOS", lines[0]["platform"])
			assert.EqualValues(t, 4, lines[0]["letters"])
			assert.EqualValues(t, tc.rows, lines[0]["rows"])
			assert.Equal(t, tc.none, strings.Contains(r.logged.String(), "Plex lists the caller no Live TV guide to search"))

			assert.NotContains(t, r.logged.String(), "dune")
			assert.NotContains(t, r.logged.String(), tc.token)
		})
	}
}
