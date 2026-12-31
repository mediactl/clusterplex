package search_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexsearch "github.com/mediactl/clusterplex/pkg/plex/search"
)

// The cloud titles of testdata the pages are asked of: every value made
// up, in the shapes the cloud answered on 2026-12-30. A film rated PG, a
// film the cloud keeps for an account (and so answers with what the account
// did with it), a show rated TV-G with two seasons, and its first season
// with two episodes.
const (
	aFilm     = "0f0f0f0f0f0f0f0f0f0f0f0f"
	keptFilm  = "3c3c3c3c3c3c3c3c3c3c3c3c"
	aShow     = "1e1e1e1e1e1e1e1e1e1e1e1e"
	aSeason   = "2d2d2d2d2d2d2d2d2d2d2d2d"
	noSuch    = "9a9a9a9a9a9a9a9a9a9a9a9a"
	pagePath  = "/library/metadata/"
	titleRows = "clusterplex_search_title_requests_total"
	// asPage is what Plex for iOS 2026.24.1 asks with a page (its own log).
	asPage = "?includeExtras=1&includeOnDeck=1&includeRelated=1&includeRelatedCount=15&includeReviews=1&includeExternalMetadata=1" +
		"&excludeElements=Actor%2CCollection%2CCountry%2CDirector%2CLabel%2CLocation%2CMood%2CPart%2CProducer%2CSimilar%2CPhoto%2CVast%2CTopic%2CWriter%2CGenre%2CMedia%2CRole"
)

// titled counts the requests that named a cloud title, by platform, what
// was asked and what became of it.
func (r *rig) titled(t *testing.T, platform, asked, result string) float64 {
	t.Helper()
	families, err := r.reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != titleRows {
			continue
		}
		for _, m := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["platform"] == platform && labels["asked"] == asked && labels["result"] == result {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// cloudPage is the metadata of testdata's page of id, as the cloud wrote
// it.
func cloudPage(t *testing.T, id string) map[string]json.RawMessage {
	t.Helper()
	return cloudRows(t, "testdata/titles/"+id+".json")[0]
}

func cloudRows(t *testing.T, file string) []map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var doc struct {
		MediaContainer struct {
			Metadata []map[string]json.RawMessage `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.NotEmpty(t, doc.MediaContainer.Metadata)
	return doc.MediaContainer.Metadata
}

// paged is the container of an answer, and the metadata it holds.
func paged(t *testing.T, resp *http.Response) (map[string]json.RawMessage, []map[string]json.RawMessage, []byte) {
	t.Helper()
	require.NotNil(t, resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "json")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var doc struct {
		MediaContainer map[string]json.RawMessage `json:"MediaContainer"`
	}
	require.NoError(t, json.Unmarshal(body, &doc), "%s", body)
	var rows []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(doc.MediaContainer["Metadata"], &rows), "%s", body)
	return doc.MediaContainer, rows, body
}

// An account on trial that opens a cloud title is answered its page: the
// cloud's own, in the container Plex gives a library item's, less what the
// app asked Plex to leave out and less what an account did with the title.
// The cloud is asked the page alone: no token, no parameter, nothing of the
// caller; and once for an app that asks again.
func TestAnAccountOnTrialIsAnsweredACloudTitlesPage(t *testing.T) {
	r := newRig(t, false)
	onTrial(t, r, []string{"-source"}, member)

	resp, claimed := r.search.Divert(context.Background(), search(pagePath+aFilm+asPage, asIOS(memberToken)))
	require.True(t, claimed)
	mc, rows, body := paged(t, resp)

	assert.JSONEq(t, `1`, string(mc["size"]))
	assert.JSONEq(t, `"com.plexapp.plugins.library"`, string(mc["identifier"]), "the container is a library item's")
	assert.JSONEq(t, `false`, string(mc["allowSync"]))
	require.Len(t, rows, 1)
	cloud := cloudPage(t, aFilm)
	for _, left := range []string{"Country", "Director", "Producer", "Writer", "Genre", "Role"} {
		require.Contains(t, cloud, left, "the cloud's page has it")
		assert.NotContains(t, rows[0], left, "what the app asks Plex to leave out is left out")
	}
	require.Contains(t, cloud, "userState")
	assert.NotContains(t, rows[0], "userState")
	for field, value := range cloud {
		switch field {
		case "Country", "Director", "Producer", "Writer", "Genre", "Role", "userState":
		default:
			assert.JSONEq(t, string(value), string(rows[0][field]), "%s is as the cloud wrote it", field)
		}
	}
	assert.JSONEq(t, `"/library/metadata/`+aFilm+`"`, string(rows[0]["key"]), "which is this server's path too")
	assert.Contains(t, string(body), "poster.jpg?w=300&h=450", "an address is left as it was written")

	require.Equal(t, []string{aFilm}, r.cloud.paged())
	require.Equal(t, []string{""}, r.cloud.pageTokens)
	for _, dump := range r.cloud.dumps {
		for _, secret := range []string{memberToken, "a-phones-identifier", "iOS", "X-Plex-", "?"} {
			assert.NotContains(t, strings.SplitN(dump, "\r\n\r\n", 2)[0], secret)
		}
	}
	assert.Empty(t, r.plex.searches)
	assert.Empty(t, r.plex.alls, "Plex is asked nothing: it has no such item")
	assert.EqualValues(t, 1, r.titled(t, "iOS", "page", plexsearch.TitleServed))

	// The whole page for an app that asks nothing left out; from what is
	// kept of the first answer.
	resp, claimed = r.search.Divert(context.Background(), search(pagePath+aFilm, asIOS(memberToken)))
	require.True(t, claimed)
	_, rows, _ = paged(t, resp)
	assert.JSONEq(t, string(cloud["Role"]), string(rows[0]["Role"]))
	assert.JSONEq(t, string(cloud["Genre"]), string(rows[0]["Genre"]))
	assert.Equal(t, []string{aFilm}, r.cloud.paged(), "the cloud is asked once")
	assert.EqualValues(t, 2, r.titled(t, "iOS", "page", plexsearch.TitleServed))
}

// The cloud gives the page of a lesser known title to an account alone. It
// is asked with no token first, and with the server's own when it refuses
// that; never with the caller's. What the server's account did with the
// title, which the cloud then answers with, is not the caller's to see.
func TestAPageTheCloudKeepsForAnAccountIsAskedWithTheServersToken(t *testing.T) {
	r := newRig(t, false)
	r.cloud.accountOnly = []string{keptFilm}
	onTrial(t, r, nil, member)

	resp, claimed := r.search.Divert(context.Background(), search(pagePath+keptFilm, asIOS(memberToken)))
	require.True(t, claimed)
	_, rows, body := paged(t, resp)
	require.Len(t, rows, 1)

	assert.Equal(t, []string{"", ownerToken}, r.cloud.pageTokens)
	cloud := cloudPage(t, keptFilm)
	for _, owners := range []string{"userState", "viewCount", "viewOffset", "lastViewedAt", "userRating"} {
		require.Contains(t, cloud, owners, "the cloud's answer to an account has it")
		assert.NotContains(t, rows[0], owners)
	}
	assert.NotContains(t, string(body), "watchlistedAt")
	assert.JSONEq(t, string(cloud["title"]), string(rows[0]["title"]))
	for _, dump := range r.cloud.dumps {
		assert.NotContains(t, dump, memberToken)
	}
}

// What a title holds is the cloud's own list: a show's seasons, a season's
// episodes, each row put through the steps a search row goes through and
// without what an account did with it. The title's page is read with it,
// for the account's share. A title that holds nothing is an empty list.
func TestAnAccountOnTrialIsAnsweredWhatACloudTitleHolds(t *testing.T) {
	r := newRig(t, false)
	r.cloud.accountOnly = []string{aSeason, aSeason + "/children"}
	// A row's source goes whatever the steps are: with one the app does
	// not draw the row.
	onTrial(t, r, []string{"+librarySectionTitle=On Plex"}, member)

	resp, claimed := r.search.Divert(context.Background(), search(pagePath+aShow+"/children", asIOS(memberToken)))
	require.True(t, claimed)
	mc, rows, _ := paged(t, resp)
	seasons := cloudRows(t, "testdata/children/"+aShow+".json")
	require.Len(t, rows, len(seasons))
	assert.JSONEq(t, `2`, string(mc["size"]))
	assert.JSONEq(t, `"com.plexapp.plugins.library"`, string(mc["identifier"]))
	for i, season := range seasons {
		require.Contains(t, season, "source")
		assert.NotContains(t, rows[i], "source")
		assert.NotContains(t, rows[i], "userState")
		assert.JSONEq(t, `"On Plex"`, string(rows[i]["librarySectionTitle"]), "a row is put through the trial's steps")
		for _, field := range []string{"ratingKey", "key", "title", "type", "index", "thumb", "parentRatingKey"} {
			assert.JSONEq(t, string(season[field]), string(rows[i][field]), field)
		}
	}
	assert.JSONEq(t, `"/library/metadata/`+aSeason+`/children"`, string(rows[0]["key"]), "a season is opened the same way")
	assert.Equal(t, []string{aShow, aShow + "/children"}, r.cloud.pages, "the page, for the share, and then the list")
	assert.EqualValues(t, 1, r.titled(t, "iOS", "children", plexsearch.TitleServed))

	// The season's episodes, which the cloud keeps for an account.
	resp, claimed = r.search.Divert(context.Background(), search(pagePath+aSeason+"/children", asIOS(memberToken)))
	require.True(t, claimed)
	_, rows, _ = paged(t, resp)
	episodes := cloudRows(t, "testdata/children/"+aSeason+".json")
	require.Len(t, rows, len(episodes))
	for i, episode := range episodes {
		require.Contains(t, episode, "viewCount")
		assert.NotContains(t, rows[i], "viewCount")
		assert.NotContains(t, rows[i], "userState")
		assert.JSONEq(t, string(episode["title"]), string(rows[i]["title"]))
	}

	// A film holds nothing: the cloud has no list for it.
	resp, claimed = r.search.Divert(context.Background(), search(pagePath+aFilm+"/children", asIOS(memberToken)))
	require.True(t, claimed)
	mc, rows, body := paged(t, resp)
	assert.Empty(t, rows)
	assert.JSONEq(t, `0`, string(mc["size"]))
	assert.Contains(t, string(body), `"Metadata":[]`)
}

// The steps of a trial's page: its metadata goes through them after what
// the app left out, and a step that begins with "@" sets a field of the
// container.
func TestAPageGoesThroughTheTrialsSteps(t *testing.T) {
	r := newRig(t, false)
	shape, err := plexsearch.ParseShape([]string{"-source"})
	require.NoError(t, err)
	page, err := plexsearch.ParseShape([]string{"-slug", "+librarySectionID=0", `+Extras={"size":0}`, "genre", "@librarySectionTitle=On Plex", "@librarySectionID=0"})
	require.NoError(t, err)
	r.rule.Trial = plexsearch.Trial{Accounts: []int64{member}, Shape: shape, Page: page}

	resp, claimed := r.search.Divert(context.Background(), search(pagePath+aFilm, asIOS(memberToken)))
	require.True(t, claimed)
	mc, rows, _ := paged(t, resp)
	assert.NotContains(t, rows[0], "slug")
	assert.JSONEq(t, `0`, string(rows[0]["librarySectionID"]))
	assert.JSONEq(t, `{"size":0}`, string(rows[0]["Extras"]))
	assert.JSONEq(t, `[{"tag":"Drama"}]`, string(rows[0]["Genre"]))
	assert.NotContains(t, rows[0], "librarySectionTitle", "a container's field is not the metadata's")
	assert.JSONEq(t, `"On Plex"`, string(mc["librarySectionTitle"]))
	assert.JSONEq(t, `0`, string(mc["librarySectionID"]))
	assert.JSONEq(t, `1`, string(mc["size"]))

	// A row of a search is not given a container's field.
	r.plex.listed = []string{dune2021}
	found, _ := answer(t, r, byPhone(memberToken))
	md, _ := metadata(t, found[len(found)-1])
	assert.NotContains(t, md, "librarySectionTitle")
}

// A page is for an account on trial that may be shown the title. Anyone
// else's request goes on to Plex, whose 404 it is, and the cloud is not
// asked for an account the rule does not take in.
func TestACloudTitlesPageIsLeftToPlex(t *testing.T) {
	for _, tc := range []struct {
		name, uri, token, accept string
		accounts                 []int64
		result                   string
		asked                    bool
	}{
		{name: "a member the trial does not name", uri: pagePath + aFilm, token: memberToken, accounts: []int64{12}, result: plexsearch.TitleNotTaken},
		{name: "no account on trial", uri: pagePath + aFilm, token: memberToken, result: plexsearch.TitleNotTaken},
		{name: "the owner", uri: pagePath + aFilm, token: ownerToken, accounts: []int64{0, member}, result: plexsearch.TitleNotTaken},
		{name: "one of the owner's devices", uri: pagePath + aFilm, token: deviceToken, accounts: []int64{0, member}, result: plexsearch.TitleNotTaken},
		{name: "a friend named, where the rule is for managed accounts", uri: pagePath + aFilm, token: friendToken, accounts: []int64{13}, result: plexsearch.TitleNotTaken},
		{name: "an account plex.tv does not list", uri: pagePath + aFilm, token: "a-token-nobody-knows", accounts: []int64{member}, result: plexsearch.TitleNotTaken},
		{name: "asked in XML", uri: pagePath + aFilm, token: memberToken, accept: "application/xml", accounts: []int64{member}, result: plexsearch.TitleNotJSON},
		{name: "a title the cloud does not have", uri: pagePath + noSuch, token: memberToken, accounts: []int64{member}, result: plexsearch.TitleUnknown, asked: true},
		{name: "what a title the cloud does not have holds", uri: pagePath + noSuch + "/children", token: memberToken, accounts: []int64{member}, result: plexsearch.TitleUnknown, asked: true},
		{name: "a film rated PG, under the Younger Kid profile", uri: pagePath + aFilm, token: kidToken, accounts: []int64{12}, result: plexsearch.TitleWithheld, asked: true},
		{name: "a film with no rating, under the Younger Kid profile", uri: pagePath + keptFilm, token: kidToken, accounts: []int64{12}, result: plexsearch.TitleWithheld, asked: true},
		{name: "a film, for a share that shows films by a label", uri: pagePath + aFilm, token: labelToken, accounts: []int64{15}, result: plexsearch.TitleWithheld, asked: true},
		{name: "what a film the share does not show holds", uri: pagePath + aFilm + "/children", token: kidToken, accounts: []int64{12}, result: plexsearch.TitleWithheld, asked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, false)
			onTrial(t, r, []string{"-source"}, tc.accounts...)
			header := asIOS(tc.token)
			if tc.accept != "" {
				header["Accept"] = tc.accept
			}
			resp, claimed := r.search.Divert(context.Background(), search(tc.uri, header))
			assert.False(t, claimed)
			assert.Nil(t, resp)
			assert.Equal(t, tc.asked, len(r.cloud.paged()) > 0, "whether the cloud was asked")
			what := "page"
			if strings.HasSuffix(tc.uri, "/children") {
				what = "children"
			}
			assert.EqualValues(t, 1, r.titled(t, "iOS", what, tc.result))
			assert.Empty(t, r.plex.searches)
		})
	}
}

// An account's share holds for a page as it does for a search: under the
// Younger Kid profile a show rated TV-G opens, and its seasons.
func TestAPageAnAccountsShareAllowsIsAnswered(t *testing.T) {
	r := newRig(t, false)
	onTrial(t, r, []string{"-source"}, 12, 15)
	for _, uri := range []string{pagePath + aShow, pagePath + aShow + "/children"} {
		resp, claimed := r.search.Divert(context.Background(), search(uri, asIOS(kidToken)))
		require.True(t, claimed, uri)
		_, rows, _ := paged(t, resp)
		assert.NotEmpty(t, rows)
	}
	// A share that shows films by a label still shows the show, whose
	// rating its own filter allows.
	resp, claimed := r.search.Divert(context.Background(), search(pagePath+aShow, asIOS(labelToken)))
	require.True(t, claimed)
	_, rows, _ := paged(t, resp)
	assert.Len(t, rows, 1)
}

// A cloud that does not answer leaves the request to Plex, and is not
// asked twice for it.
func TestACloudThatFailsLeavesThePageToPlex(t *testing.T) {
	r := newRig(t, false)
	r.cloud.pageStatus = http.StatusInternalServerError
	onTrial(t, r, []string{"-source"}, member)
	for _, uri := range []string{pagePath + aFilm, pagePath + aShow + "/children"} {
		resp, claimed := r.search.Divert(context.Background(), search(uri, asIOS(memberToken)))
		assert.False(t, claimed)
		assert.Nil(t, resp)
	}
	assert.EqualValues(t, 1, r.titled(t, "iOS", "page", plexsearch.TitleCloudFailed))
	assert.EqualValues(t, 1, r.titled(t, "iOS", "children", plexsearch.TitleCloudFailed))
	assert.Equal(t, []string{aFilm, aShow}, r.cloud.pages)
	// What it refuses with no token it is asked with the server's, and a
	// refusal of that is the end of it.
	r.cloud.set(func() { r.cloud.pageStatus = http.StatusUnauthorized; r.cloud.pageTokens = nil })
	_, claimed := r.search.Divert(context.Background(), search(pagePath+keptFilm, asIOS(memberToken)))
	assert.False(t, claimed)
	assert.Equal(t, []string{"", ownerToken}, r.cloud.pageTokens)

	// An answer that is another title's page is no answer.
	other, err := os.ReadFile("testdata/titles/" + aShow + ".json")
	require.NoError(t, err)
	r.cloud.set(func() { r.cloud.pageStatus = 0; r.cloud.pageBody = other })
	_, claimed = r.search.Divert(context.Background(), search(pagePath+aFilm, asIOS(memberToken)))
	assert.False(t, claimed)
	assert.EqualValues(t, 3, r.titled(t, "iOS", "page", plexsearch.TitleCloudFailed))
}

// Any other request that names a cloud title goes on to Plex, counted, and
// logged at debug by its path and the names of its parameters: what an app
// asks to play one, to mark it watched, to list its related titles is how
// the next thing to answer is known. Neither the id, a value nor a token is
// logged.
func TestAnyOtherRequestOfACloudTitleIsObserved(t *testing.T) {
	for _, tc := range []struct{ method, uri, shape string }{
		{http.MethodGet, "/:/scrobble?identifier=com.plexapp.plugins.library&key=" + aFilm, "/:/scrobble"},
		{http.MethodPut, "/:/rate?identifier=com.plexapp.plugins.library&key=" + aFilm + "&rating=10", "/:/rate"},
		{http.MethodGet, "/hubs/metadata/" + aFilm + "/related?count=12", "/hubs/metadata/{id}/related"},
		{http.MethodGet, "/library/metadata/" + aFilm + "/similar", "/library/metadata/{id}/similar"},
		{http.MethodPut, "/library/metadata/" + aFilm, "/library/metadata/{id}"},
		{http.MethodGet, "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F" + aFilm + "&directPlay=1", "/video/:/transcode/universal/decision"},
		{http.MethodPost, "/playQueues?type=video&uri=server%3A%2F%2Fmach%2Fcom.plexapp.plugins.library%2Flibrary%2Fmetadata%2F" + aShow + "%2Fchildren", "/playQueues"},
		{http.MethodGet, "/:/timeline?ratingKey=" + aFilm + "&key=%2Flibrary%2Fmetadata%2F" + aFilm + "&state=playing", "/:/timeline"},
	} {
		t.Run(tc.method+" "+tc.shape, func(t *testing.T) {
			r := newRig(t, false)
			onTrial(t, r, []string{"-source"}, member)
			req := httptest.NewRequest(tc.method, tc.uri, nil)
			for k, v := range asIOS(memberToken) {
				req.Header.Set(k, v)
			}
			resp, claimed := r.search.Divert(context.Background(), req)
			assert.False(t, claimed)
			assert.Nil(t, resp)
			assert.Empty(t, r.cloud.paged())
			assert.EqualValues(t, 1, r.titled(t, "iOS", "other", plexsearch.TitleObserved))

			var lines []map[string]any
			for line := range strings.SplitSeq(strings.TrimSpace(r.logged.String()), "\n") {
				var entry map[string]any
				require.NoError(t, json.Unmarshal([]byte(line), &entry), line)
				if entry["msg"] == "a request named a title of the cloud's" {
					lines = append(lines, entry)
				}
			}
			require.Len(t, lines, 1)
			assert.Equal(t, tc.method, lines[0]["method"])
			assert.Equal(t, tc.shape, lines[0]["path"])
			assert.Equal(t, "managed", lines[0]["caller"])
			assert.Equal(t, plexsearch.TitleObserved, lines[0]["result"])
			names := []any{}
			for name := range req.URL.Query() {
				names = append(names, name)
			}
			assert.ElementsMatch(t, names, lines[0]["params"])
			for _, secret := range []string{aFilm, aShow, memberToken, "playing", "mach"} {
				assert.NotContains(t, r.logged.String(), secret)
			}
		})
	}
}

// A request of one of Plex's own items is not looked at, nor is anything
// while the search adds no titles; and a search for words that look like a
// cloud title's id is a search.
func TestOnlyACloudTitleIsLookedAt(t *testing.T) {
	r := newRig(t, false)
	onTrial(t, r, []string{"-source"}, member)
	for _, uri := range []string{"/library/metadata/12345", "/library/metadata/12345/children", "/:/scrobble?identifier=com.plexapp.plugins.library&key=12345", "/library/metadata/" + aFilm + "0"} {
		resp, claimed := r.search.Divert(context.Background(), search(uri, asIOS(memberToken)))
		assert.False(t, claimed, uri)
		assert.Nil(t, resp)
	}
	families, err := r.reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		assert.NotEqual(t, titleRows, f.GetName(), "nothing was counted")
	}

	observing := newRig(t, true)
	onTrial(t, observing, []string{"-source"}, member)
	_, claimed := observing.search.Divert(context.Background(), search(pagePath+aFilm, asIOS(memberToken)))
	assert.False(t, claimed)
	assert.Empty(t, observing.cloud.paged())

	r.plex.listed = []string{dune2021}
	resp, claimed := r.search.Divert(context.Background(), search("/library/search?query="+aFilm+"&searchTypes=movies%2Ctv&limit=100", asIOS(memberToken)))
	require.True(t, claimed)
	require.NotNil(t, resp)
	assert.Empty(t, r.cloud.paged(), "the words went to the cloud as words")
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultTrial))
}
