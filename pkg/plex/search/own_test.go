package search_test

// What is settled of an app that draws every row of a search as one of the
// server's (Plex for iOS; search.go and title.go), with no trial and nothing
// set by hand: the rule as the chart renders it, mode add for the managed
// accounts. These tests are what keeps a managed member's search, the page
// it opens and the Watchlist button on that page from being lost (owner,
// 2026-12-30: "Lock this in").

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexplatform "github.com/mediactl/clusterplex/pkg/plex/platform"
	plexsearch "github.com/mediactl/clusterplex/pkg/plex/search"
)

// A managed member's search by Plex for iOS gains the cloud's titles the
// library lacks, after Plex's own rows: each with no source, which is what
// that app throws its screen away on, and otherwise exactly as the cloud
// wrote it, so that its key is the path this server answers its page at.
func TestAPhonesSearchGainsTheCloudsTitlesAsTheServersOwn(t *testing.T) {
	r := newRig(t, false)
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}
	require.Empty(t, r.rule.Trial.Accounts, "no trial")

	rows, body := answer(t, r, byPhone(memberToken))
	own, _ := results(t, plexOwn(t, r, askedByIOS))
	require.Len(t, rows, len(own)+2, "Plex's own, then the two titles the library lacks")
	for i, row := range own {
		assert.JSONEq(t, string(row), string(rows[i]), "Plex's own row %d", i)
	}
	for i, guid := range []string{prophecy, partThree} {
		cloud, score := metadata(t, json.RawMessage(cloudTitle(t, guid)))
		got, gotScore := metadata(t, rows[len(own)+i])
		assert.Equal(t, score, gotScore, "the row keeps the cloud's score")

		require.Contains(t, cloud, "source", "the cloud names its provider on every title")
		assert.NotContains(t, got, "source")
		assert.Len(t, got, len(cloud)-1, "nothing else is taken, and nothing given")
		for field, value := range cloud {
			if field != "source" {
				assert.JSONEq(t, string(value), string(got[field]), "%s is as the cloud wrote it", field)
			}
		}
		var key, id string
		require.NoError(t, json.Unmarshal(got["key"], &key))
		require.NoError(t, json.Unmarshal(got["ratingKey"], &id))
		assert.Regexp(t, `^/library/metadata/`+id+`(/children)?$`, key, "the row opens at the page this server answers")
		assert.Regexp(t, `^[0-9a-f]{24}$`, id)
	}
	assert.NotContains(t, string(body), `\u0026`, "an address is left as it was written")

	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultAdded))
	assert.Zero(t, r.counted(t, "iOS", "library", plexsearch.ResultTrial))
	assert.Zero(t, r.counted(t, "iOS", "library", plexsearch.ResultLibraryOnly))
	assert.Equal(t, 1, r.cloud.times())
	require.Len(t, r.plex.alls, 1, "the library is asked what it holds, as the member")
	assert.Equal(t, memberToken, r.plex.alls[0].Header.Get("X-Plex-Token"))
}

// Only an app seen to draw such a row, and to open it, is given one. Any
// other that does not ask for media outside the library is left to Plex,
// and the cloud is not asked: what it makes of the row is not known, and the
// one app that was given a row it could not draw lost its whole screen.
func TestOnlyAnAppSeenToOpenThemGainsTheTitlesAsTheServersOwn(t *testing.T) {
	for _, tc := range []struct {
		platform string
		gains    bool
	}{
		{platform: "iOS", gains: true},
		{platform: "ios", gains: true},
		{platform: "Android"},
		{platform: "tvOS"},
		{platform: "Roku"},
		{platform: "Chrome"},
		{platform: "iOSish"},
		{platform: ""},
	} {
		t.Run("platform "+tc.platform, func(t *testing.T) {
			r := newRig(t, false)
			r.rule.Guide = false
			r.plex.listed = []string{dune2021}
			r.plex.held = []string{dune1984}
			header := asIOS(memberToken)
			header["X-Plex-Platform"] = tc.platform
			label := plexplatform.Label(tc.platform)

			resp, claimed := r.search.Divert(context.Background(), search(askedByIOS, header))
			require.Equal(t, tc.gains, claimed)
			if !tc.gains {
				assert.Nil(t, resp)
				assert.Zero(t, r.cloud.times())
				assert.Empty(t, r.plex.searches)
				assert.EqualValues(t, 1, r.counted(t, label, "library", plexsearch.ResultLibraryOnly))
				return
			}
			rows, _ := answer(t, r, search(askedByIOS, header))
			md, _ := metadata(t, rows[len(rows)-1])
			assert.Contains(t, md, "slug", "a title of the cloud's")
			assert.NotContains(t, md, "source")
			assert.EqualValues(t, 2, r.counted(t, label, "library", plexsearch.ResultAdded))
		})
	}
}

// The titles are for the accounts the rule adds them for, in that app as
// in any other: the owner's search, a friend's and one whose account is not
// known are Plex's, and the cloud is not asked.
func TestAPhonesSearchIsForTheAccountsTheRuleTakes(t *testing.T) {
	for _, tc := range []struct{ name, token, result string }{
		{name: "the owner, by the server's token", token: ownerToken, result: plexsearch.ResultOwner},
		{name: "the owner, by a device's", token: deviceToken, result: plexsearch.ResultOwner},
		{name: "a friend", token: friendToken, result: plexsearch.ResultNotManaged},
		{name: "an account plex.tv does not list", token: "a-token-nobody-knows", result: plexsearch.ResultUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, false)
			r.rule.Guide = false
			r.plex.listed = []string{dune2021}

			resp, claimed := r.search.Divert(context.Background(), byPhone(tc.token))
			assert.False(t, claimed)
			assert.Nil(t, resp)
			assert.Zero(t, r.cloud.times())
			assert.Empty(t, r.plex.searches)
			assert.EqualValues(t, 1, r.counted(t, "iOS", "library", tc.result))
		})
	}

	t.Run("a friend, where the rule is for everyone", func(t *testing.T) {
		r := newRig(t, false)
		r.rule.Guide, r.rule.Everyone = false, true
		r.plex.listed = []string{dune2021}
		r.plex.held = []string{dune1984}
		rows, _ := answer(t, r, byPhone(friendToken))
		md, _ := metadata(t, rows[len(rows)-1])
		assert.Contains(t, md, "slug")
		assert.NotContains(t, md, "source")
	})

	t.Run("a rule that only counts", func(t *testing.T) {
		r := newRig(t, true)
		resp, claimed := r.search.Divert(context.Background(), byPhone(memberToken))
		assert.False(t, claimed)
		assert.Nil(t, resp)
		assert.Zero(t, r.cloud.times())
		assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultObserved))
	})
}

// A search that asks for media outside the library is answered as before,
// whatever its app: each title exactly as the cloud wrote it, source and
// all, which is what an app that asks draws a row by.
func TestASearchThatAsksForTheTitlesKeepsTheirSource(t *testing.T) {
	r := newRig(t, false)
	r.rule.Guide = false
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}

	rows, _ := answer(t, r, search(askedByIOS+"&includeExternalMedia=1", asIOS(memberToken)))
	require.Len(t, rows, 4)
	assert.JSONEq(t, cloudTitle(t, prophecy), string(rows[2]))
	assert.JSONEq(t, cloudTitle(t, partThree), string(rows[3]))
	md, _ := metadata(t, rows[3])
	assert.Contains(t, md, "source")
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultAdded))
}

// An account's share holds in that app as in any other: under the Younger
// Kid profile the search gains the titles its ratings allow and no other.
func TestAPhonesSearchShowsAnAccountWhatItsShareAllows(t *testing.T) {
	fixture, err := os.ReadFile("testdata/cloud-bluey.json")
	require.NoError(t, err)
	r := newRig(t, false)
	r.cloud.body = fixture

	rows, _ := answer(t, r, byPhone(kidToken))
	var got []string
	for _, row := range rows {
		md, _ := metadata(t, row)
		if md == nil {
			continue // Plex's row for a person
		}
		var guid string
		require.NoError(t, json.Unmarshal(md["guid"], &guid))
		got = append(got, guid)
		assert.NotContains(t, md, "source")
	}
	assert.Equal(t, []string{bluey, blueyMinis}, got)
	assert.EqualValues(t, 1, r.withheld(t, plexsearch.WithheldRating))
	assert.EqualValues(t, 1, r.withheld(t, plexsearch.WithheldUnrated))
}

// With a Live TV guide the order is Plex's own rows, the titles, the
// guide's rows, each of the guide's as Plex wrote it.
func TestAPhonesTitlesGoBeforeTheGuidesRows(t *testing.T) {
	r, guide := guideRig(t)

	rows, _ := answer(t, r, byPhone(memberToken))
	own, _ := results(t, plexOwn(t, r, askedByIOS))
	require.Len(t, rows, len(own)+4+len(guide), "the library holds none of the cloud's four")
	for i, row := range own {
		assert.JSONEq(t, string(row), string(rows[i]), "Plex's own row %d", i)
	}
	for i := range 4 {
		md, _ := metadata(t, rows[len(own)+i])
		assert.Contains(t, md, "slug", "a title of the cloud's")
		assert.NotContains(t, md, "source")
	}
	for i, row := range guide {
		assert.JSONEq(t, string(row), string(rows[len(own)+4+i]), "the guide's row %d", i)
	}
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultAdded))
	assert.EqualValues(t, len(guide), guideRows(t, r))
}

// A managed member who opens such a row is answered the title's page, and
// what a show holds, with no trial: the answer the app draws its page from,
// Watchlist button and all, where Plex's own is a 404. Whatever the app:
// the page is asked of a row the divert wrote.
func TestAManagedMemberIsAnsweredACloudTitlesPage(t *testing.T) {
	for _, platform := range []string{"iOS", "Android", ""} {
		t.Run("platform "+platform, func(t *testing.T) {
			r := newRig(t, false)
			require.Empty(t, r.rule.Trial.Accounts, "no trial")
			header := asIOS(memberToken)
			header["X-Plex-Platform"] = platform
			label := plexplatform.Label(platform)

			resp, claimed := r.search.Divert(context.Background(), search(pagePath+aFilm+asPage, header))
			require.True(t, claimed)
			mc, rows, _ := paged(t, resp)
			require.Len(t, rows, 1)
			assert.JSONEq(t, `"com.plexapp.plugins.library"`, string(mc["identifier"]))
			cloud := cloudPage(t, aFilm)
			assert.JSONEq(t, string(cloud["guid"]), string(rows[0]["guid"]), "Plex's own guid, which the app's Watchlist button goes by")
			assert.JSONEq(t, string(cloud["title"]), string(rows[0]["title"]))
			assert.JSONEq(t, `"/library/metadata/`+aFilm+`"`, string(rows[0]["key"]))
			assert.NotContains(t, rows[0], "source")
			assert.NotContains(t, rows[0], "userState")
			assert.EqualValues(t, 1, r.titled(t, label, "page", plexsearch.TitleServed))

			resp, claimed = r.search.Divert(context.Background(), search(pagePath+aShow+"/children", header))
			require.True(t, claimed)
			_, rows, _ = paged(t, resp)
			seasons := cloudRows(t, "testdata/children/"+aShow+".json")
			require.Len(t, rows, len(seasons))
			for i, season := range seasons {
				require.Contains(t, season, "source")
				assert.NotContains(t, rows[i], "source")
				assert.JSONEq(t, string(season["key"]), string(rows[i]["key"]))
			}
			assert.EqualValues(t, 1, r.titled(t, label, "children", plexsearch.TitleServed))
			for _, dump := range r.cloud.dumps {
				assert.NotContains(t, dump, memberToken, "nothing of the member goes to the cloud")
			}
			assert.Empty(t, r.plex.searches)
		})
	}
}

// The page is answered while the rule adds titles, and for the accounts it
// adds them for.
func TestAPageIsAnsweredWhileTheRuleAddsTitles(t *testing.T) {
	r := newRig(t, true)
	resp, claimed := r.search.Divert(context.Background(), search(pagePath+aFilm, asIOS(memberToken)))
	assert.False(t, claimed, "a rule that only counts answers no page")
	assert.Nil(t, resp)
	assert.Empty(t, r.cloud.paged())

	r = newRig(t, false)
	for _, token := range []string{ownerToken, deviceToken, friendToken, "a-token-nobody-knows"} {
		resp, claimed := r.search.Divert(context.Background(), search(pagePath+aFilm, asIOS(token)))
		assert.False(t, claimed, token)
		assert.Nil(t, resp)
	}
	assert.Empty(t, r.cloud.paged(), "and the cloud is not asked for them")
	assert.EqualValues(t, 4, r.titled(t, "iOS", "page", plexsearch.TitleNotTaken))
}

// A trial is an instrument beside the rule, for its accounts alone: its
// steps reshape their rows and their pages in place of the rule's own, and
// no one else's.
func TestATrialsStepsAreForItsAccountsAlone(t *testing.T) {
	r := newRig(t, false)
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}
	shape, err := plexsearch.ParseShape([]string{"-source", "+librarySectionTitle=On Plex"})
	require.NoError(t, err)
	page, err := plexsearch.ParseShape([]string{"+librarySectionID=0", "@librarySectionTitle=On Plex"})
	require.NoError(t, err)
	// The kid is on trial; the member is not.
	r.rule.Trial = plexsearch.Trial{Accounts: []int64{12}, Shape: shape, Page: page}

	rows, _ := answer(t, r, byPhone(memberToken))
	md, _ := metadata(t, rows[len(rows)-1])
	assert.NotContains(t, md, "source")
	assert.NotContains(t, md, "librarySectionTitle", "the member's row is the rule's own")
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultAdded))

	resp, claimed := r.search.Divert(context.Background(), search(pagePath+aShow, asIOS(memberToken)))
	require.True(t, claimed)
	mc, pageRows, _ := paged(t, resp)
	assert.NotContains(t, pageRows[0], "librarySectionID")
	assert.NotContains(t, mc, "librarySectionTitle")
	resp, claimed = r.search.Divert(context.Background(), search(pagePath+aShow+"/children", asIOS(memberToken)))
	require.True(t, claimed)
	_, held, _ := paged(t, resp)
	require.NotEmpty(t, held)
	assert.NotContains(t, held[0], "librarySectionTitle")

	// The account on trial is given the trial's.
	resp, claimed = r.search.Divert(context.Background(), search(pagePath+aShow, asIOS(kidToken)))
	require.True(t, claimed)
	mc, pageRows, _ = paged(t, resp)
	assert.JSONEq(t, `0`, string(pageRows[0]["librarySectionID"]))
	assert.JSONEq(t, `"On Plex"`, string(mc["librarySectionTitle"]))
	resp, claimed = r.search.Divert(context.Background(), search(pagePath+aShow+"/children", asIOS(kidToken)))
	require.True(t, claimed)
	_, held, _ = paged(t, resp)
	require.NotEmpty(t, held)
	assert.JSONEq(t, `"On Plex"`, string(held[0]["librarySectionTitle"]))

	// A trial with no step still gives its account the titles as the cloud
	// wrote them, in the app the rule would write them for: what a later
	// version of the app is measured against.
	r.rule.Trial = plexsearch.Trial{Accounts: []int64{member}}
	rows, _ = answer(t, r, byPhone(memberToken))
	assert.JSONEq(t, cloudTitle(t, partThree), string(rows[len(rows)-1]))
	assert.True(t, strings.Contains(string(rows[len(rows)-1]), "tv.plex.provider.discover"))
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultTrial))
}

// A trial takes its accounts in whatever their app: it is how an app not yet
// seen to draw such a row is tried, before it is one of the rule's.
func TestATrialIsForAnyApp(t *testing.T) {
	r := newRig(t, false)
	r.rule.Guide = false
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}
	onTrial(t, r, []string{"-source", "+librarySectionTitle=On Plex"}, member)
	header := asIOS(memberToken)
	header["X-Plex-Platform"] = "Android"

	rows, _ := answer(t, r, search(askedByIOS, header))
	md, _ := metadata(t, rows[len(rows)-1])
	assert.NotContains(t, md, "source")
	assert.JSONEq(t, `"On Plex"`, string(md["librarySectionTitle"]))
	assert.EqualValues(t, 1, r.counted(t, "Android", "library", plexsearch.ResultTrial))
}

// An app is told by X-Plex-Platform, which it sends as a header or, as a
// browser app does, in the query.
func TestAPhoneIsToldByItsPlatformWhereverItIsSent(t *testing.T) {
	r := newRig(t, false)
	r.rule.Guide = false
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}
	uri := askedByIOS + "&X-Plex-Platform=iOS&X-Plex-Token=" + memberToken
	resp, claimed := r.search.Divert(context.Background(), search(uri, nil))
	require.True(t, claimed)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultAdded))
}
