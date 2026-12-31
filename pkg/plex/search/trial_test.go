package search_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexsearch "github.com/mediactl/clusterplex/pkg/plex/search"
)

// member is the plex.tv id the rig's directory gives the managed member.
const member = 11

// libraryLike are steps that give a title of the cloud's what a row of the
// Live TV guide has and take from it what such a row has not.
var libraryLike = []string{"-source", "-slug", "+librarySectionTitle=On Plex", "+librarySectionID=0", "+summary=", "image", "genre"}

// onTrial puts accounts on trial in r, their titles reshaped by steps.
func onTrial(t *testing.T, r *rig, steps []string, accounts ...int64) {
	t.Helper()
	shape, err := plexsearch.ParseShape(steps)
	require.NoError(t, err)
	r.rule.Trial = plexsearch.Trial{Accounts: accounts, Shape: shape}
}

// byPhone is the search Plex for iOS makes, as token's account.
func byPhone(token string) *http.Request { return search(askedByIOS, asIOS(token)) }

// metadata is a row's metadata by field, and the row's score.
func metadata(t *testing.T, row json.RawMessage) (map[string]json.RawMessage, string) {
	t.Helper()
	var whole struct {
		Score    json.RawMessage            `json:"score"`
		Metadata map[string]json.RawMessage `json:"Metadata"`
	}
	require.NoError(t, json.Unmarshal(row, &whole), "%s", row)
	return whole.Metadata, string(whole.Score)
}

// answer is what r answers req: its rows, and its body.
func answer(t *testing.T, r *rig, req *http.Request) ([]json.RawMessage, []byte) {
	t.Helper()
	resp, claimed := r.search.Divert(context.Background(), req)
	require.True(t, claimed)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	rows, size := results(t, body)
	assert.Equal(t, len(rows), size)
	return rows, body
}

// An account on trial gains the cloud's titles in the search Plex for iOS
// makes, which asks for no media outside the library: the same titles a
// search that asks for them gains, after Plex's own rows, each reshaped by
// the trial's steps and otherwise as the cloud wrote it.
func TestAnAccountOnTrialGainsTheCloudsTitlesReshaped(t *testing.T) {
	r := newRig(t, false)
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}
	onTrial(t, r, libraryLike, member)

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

		assert.NotContains(t, got, "source")
		assert.NotContains(t, got, "slug")
		assert.JSONEq(t, `"On Plex"`, string(got["librarySectionTitle"]))
		assert.JSONEq(t, `0`, string(got["librarySectionID"]), "a value that is JSON is set as JSON")
		assert.JSONEq(t, `""`, string(got["summary"]))

		var title, thumb, art string
		require.NoError(t, json.Unmarshal(cloud["title"], &title))
		require.NoError(t, json.Unmarshal(cloud["thumb"], &thumb))
		require.NoError(t, json.Unmarshal(cloud["art"], &art))
		var images []map[string]string
		require.NoError(t, json.Unmarshal(got["Image"], &images))
		assert.Equal(t, []map[string]string{
			{"alt": title, "type": "coverPoster", "url": thumb},
			{"alt": title, "type": "background", "url": art},
		}, images)

		var before, after []map[string]any
		require.NoError(t, json.Unmarshal(cloud["Genre"], &before))
		require.NoError(t, json.Unmarshal(got["Genre"], &after))
		require.Len(t, after, len(before))
		require.NotEmpty(t, after)
		for j := range after {
			assert.Equal(t, map[string]any{"tag": before[j]["tag"]}, after[j], "a genre names its tag alone")
			assert.Greater(t, len(before[j]), 1, "where the cloud's names more")
		}

		for field, value := range cloud {
			switch field {
			case "source", "slug", "Genre":
			default:
				assert.JSONEq(t, string(value), string(got[field]), "%s is as the cloud wrote it", field)
			}
		}
	}
	assert.NotContains(t, string(body), `\u0026`, "an address is left as it was written")

	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultTrial))
	require.Len(t, r.plex.alls, 1, "the library is asked what it holds, as for any search that gains titles")
	assert.Equal(t, memberToken, r.plex.alls[0].Header.Get("X-Plex-Token"))
}

// A trial with no step gives the titles as the cloud wrote them: what the
// app is known to fail on, and what a round of the trial is measured
// against.
func TestATrialWithNoStepGivesTheTitlesAsTheCloudWroteThem(t *testing.T) {
	r := newRig(t, false)
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}
	onTrial(t, r, nil, member)

	rows, _ := answer(t, r, byPhone(memberToken))
	require.Len(t, rows, 4)
	assert.JSONEq(t, cloudTitle(t, prophecy), string(rows[2]))
	assert.JSONEq(t, cloudTitle(t, partThree), string(rows[3]))
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultTrial))
}

// A trial is for the accounts it names, and for none the rule leaves out:
// anyone else's search that asks for no media outside the library is
// Plex's, and the cloud is not asked.
func TestATrialIsForItsAccountsAlone(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		accounts    []int64
	}{
		{name: "a member the trial does not name", token: memberToken, accounts: []int64{12}},
		{name: "no account on trial", token: memberToken},
		{name: "the owner, by the server's token", token: ownerToken, accounts: []int64{0, member}},
		{name: "the owner, by a device's", token: deviceToken, accounts: []int64{0, member}},
		{name: "a friend named, where the rule is for managed accounts", token: friendToken, accounts: []int64{13}},
		{name: "an account plex.tv does not list", token: "a-token-nobody-knows", accounts: []int64{0, member}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, false)
			r.plex.listed = []string{dune2021}
			onTrial(t, r, libraryLike, tc.accounts...)
			// Asked as an app that names no platform, so that the Live TV
			// guide is not asked either and the search is not claimed.
			resp, claimed := r.search.Divert(context.Background(), search(askedByIOS, map[string]string{"X-Plex-Token": tc.token}))
			assert.False(t, claimed)
			assert.Nil(t, resp)
			assert.Zero(t, r.cloud.times())
			assert.Empty(t, r.plex.searches)
			assert.EqualValues(t, 1, r.counted(t, "none", "library", plexsearch.ResultLibraryOnly))
		})
	}
}

// A trial changes nothing of a search that asks for media outside the
// library: its account gains the titles as the cloud wrote them, as before.
func TestATrialLeavesASearchThatAsksForTheTitlesAsItWas(t *testing.T) {
	r := newRig(t, false)
	r.plex.listed = []string{dune2021}
	r.plex.held = []string{dune1984}
	onTrial(t, r, libraryLike, member)

	rows, _ := answer(t, r, search(asMember(asked), nil))
	require.Len(t, rows, 4)
	assert.JSONEq(t, cloudTitle(t, prophecy), string(rows[2]))
	assert.JSONEq(t, cloudTitle(t, partThree), string(rows[3]))
	assert.EqualValues(t, 1, r.counted(t, "Chrome", "library", plexsearch.ResultAdded))
	assert.Zero(t, r.counted(t, "Chrome", "library", plexsearch.ResultTrial))
}

// A trial shows an account no more than its share allows: a title withheld
// from a search that asks for it is withheld from the trial's.
func TestATrialShowsAnAccountWhatItsShareAllows(t *testing.T) {
	fixture, err := os.ReadFile("testdata/cloud-bluey.json")
	require.NoError(t, err)
	r := newRig(t, false)
	r.cloud.body = fixture
	onTrial(t, r, libraryLike, 12)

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
		assert.NotContains(t, md, "source", "and each is reshaped")
	}
	assert.Equal(t, []string{bluey, blueyMinis}, got)
	assert.EqualValues(t, 1, r.withheld(t, plexsearch.WithheldRating))
	assert.EqualValues(t, 1, r.withheld(t, plexsearch.WithheldUnrated))
}

// With a Live TV guide the order is Plex's own rows, the titles, the
// guide's rows, and the search is counted as the trial's.
func TestATrialsTitlesGoBeforeTheGuidesRows(t *testing.T) {
	r, guide := guideRig(t)
	onTrial(t, r, libraryLike, member)

	rows, _ := answer(t, r, byPhone(memberToken))
	own, _ := results(t, plexOwn(t, r, askedByIOS))
	require.Len(t, rows, len(own)+4+len(guide), "the library holds none of the cloud's four")
	for i, row := range own {
		assert.JSONEq(t, string(row), string(rows[i]), "Plex's own row %d", i)
	}
	for i := range 4 {
		md, _ := metadata(t, rows[len(own)+i])
		assert.NotContains(t, md, "source")
		assert.Contains(t, md, "Image")
	}
	for i, row := range guide {
		assert.JSONEq(t, string(row), string(rows[len(own)+4+i]), "the guide's row %d", i)
	}
	assert.EqualValues(t, 1, r.counted(t, "iOS", "library", plexsearch.ResultTrial))
	assert.EqualValues(t, len(guide), guideRows(t, r))
}

// The steps of a trial as the config file lists them: a step that is none
// refuses the whole list, so that a round is the shape it states or the
// last one.
func TestTheStepsOfATrial(t *testing.T) {
	for _, steps := range [][]string{
		nil,
		{"-source"},
		{" -source ", "+librarySectionID=0", "+librarySectionTitle=On Plex", "+summary=", `+Media=[{"id":1}]`, "image", "genre"},
		{"+key=/library/metadata/1?a=b"},
	} {
		shape, err := plexsearch.ParseShape(steps)
		require.NoError(t, err, "%q", steps)
		assert.Len(t, shape, len(steps))
	}
	for _, steps := range [][]string{
		{"source"},
		{"-"},
		{"-source=1"},
		{"+summary"},
		{"+=1"},
		{"-source", "images"},
		{""},
	} {
		_, err := plexsearch.ParseShape(steps)
		assert.Error(t, err, "%q", steps)
	}
}
