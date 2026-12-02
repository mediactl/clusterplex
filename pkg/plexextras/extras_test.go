package plexextras

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	movie = 1
	show  = 2
)

// What a pusher told is written onto the rows it names, by any guid the
// item lists, and put back once Plex's refresh has erased it: the one row
// Plex refreshed, without a pass over the section. An item told with no
// rating is held at none; a row nobody named is left alone, and so is the
// same guid in a section the caller did not ask for.
func TestWhatWasToldIsWrittenAndPutBackAfterARefresh(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	s := &Store{DB: conn}
	src := source(t)
	section := newSection(t, conn, "Movies "+t.Name(), 1)
	other := newSection(t, conn, "Other "+t.Name(), 1)

	heat := newRow(t, conn, section, movie, "plex://movie/"+src+"heat", "Heat")
	ronin := newRow(t, conn, section, movie, "example://movie/"+src+"ronin", "Ronin")
	cut := newRow(t, conn, section, movie, "plex://movie/"+src+"blade/edition/Final%20Cut", "Blade Runner")
	bare := newRow(t, conn, section, movie, "example://movie/"+src+"bare", "Unrated")
	notOurs := newRow(t, conn, section, movie, "example://movie/"+src+"stranger", "Not told")
	elsewhere := newRow(t, conn, other, movie, "plex://movie/"+src+"heat", "Heat")
	_, err := conn.Exec(ctx, "UPDATE metadata_items SET rating = 5.5, audience_rating = 6.6 WHERE id = ANY($1)", []int64{bare, notOurs})
	require.NoError(t, err)

	res, err := s.Write(ctx, src, Write{Items: []Item{
		{RatingKey: "heat", Type: TypeMovie, GUIDs: []string{"example://movie/" + src + "heat", "plex://movie/" + src + "heat"}, Rating: Rated(8.7), AudienceRating: Rated(8.3)},
		{RatingKey: "ronin", Type: TypeMovie, GUIDs: []string{"example://movie/" + src + "ronin"}, Rating: NotRated(), AudienceRating: Rated(7.3)},
		{RatingKey: "blade", Type: TypeMovie, GUIDs: []string{"plex://movie/" + src + "blade"}, Rating: Rated(8.9), AudienceRating: Rated(8.1)},
		{RatingKey: "bare", Type: TypeMovie, GUIDs: []string{"example://movie/" + src + "bare"}, Rating: NotRated(), AudienceRating: NotRated()},
		{RatingKey: "gone", Type: TypeMovie, GUIDs: []string{"example://movie/" + src + "not-in-plex"}, Rating: Rated(5)},
	}})
	require.NoError(t, err)
	require.Equal(t, Result{Source: src, Previous: 0, Revision: 1, Stored: 5}, res)

	n, err := s.ApplySection(ctx, section)
	require.NoError(t, err)
	require.EqualValues(t, 4, n)
	c, a := ratings(t, conn, heat)
	require.Equal(t, []*float64{f(8.7), f(8.3)}, []*float64{c, a}, "found by the second guid the item lists")
	c, a = ratings(t, conn, ronin)
	require.Nil(t, c, "no critic rating is NULL, never zero")
	require.Equal(t, f(7.3), a)
	c, a = ratings(t, conn, cut)
	require.Equal(t, []*float64{f(8.9), f(8.1)}, []*float64{c, a}, "an edition's row is the movie's")
	c, a = ratings(t, conn, bare)
	require.Nil(t, c, "an item told it has no rating is held at none")
	require.Nil(t, a)
	c, a = ratings(t, conn, notOurs)
	require.Equal(t, []*float64{f(5.5), f(6.6)}, []*float64{c, a}, "a row no item names is not the store's to rate")
	c, a = ratings(t, conn, elsewhere)
	require.Nil(t, c, "another section's row waits for its own pass")
	require.Nil(t, a)

	n, err = s.ApplySection(ctx, section)
	require.NoError(t, err)
	require.Zero(t, n, "a pass that finds every row as it should be writes nothing")

	// Plex refreshes two of them. The hook puts back the one it is told of.
	refresh(t, conn, heat)
	refresh(t, conn, cut)
	n, err = s.ApplyRow(ctx, section, heat)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	c, a = ratings(t, conn, heat)
	require.Equal(t, []*float64{f(8.7), f(8.3)}, []*float64{c, a})
	c, _ = ratings(t, conn, cut)
	require.Nil(t, c, "the other waits for its own report")
	n, err = s.ApplyRow(ctx, section, cut)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	c, a = ratings(t, conn, cut)
	require.Equal(t, []*float64{f(8.9), f(8.1)}, []*float64{c, a})

	// A row nobody named, a row of another section and no row at all.
	for _, id := range []int64{notOurs, elsewhere, 1 << 40} {
		n, err = s.ApplyRow(ctx, section, id)
		require.NoError(t, err)
		require.Zero(t, n)
	}
}

// A write reports what it changed, and its revision moves only when
// something did: an item told again as it is held is not written, a
// replace forgets what the request does not carry, and a forgotten item's
// row keeps what it holds.
func TestAWriteCountsWhatChangedAndAReplaceForgetsTheRest(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	s := &Store{DB: conn}
	src := source(t)
	section := newSection(t, conn, "Movies "+t.Name(), 1)
	a := newRow(t, conn, section, movie, "example://movie/"+src+"a", "A")
	b := newRow(t, conn, section, movie, "example://movie/"+src+"b", "B")
	item := func(id string, rating float64) Item {
		return Item{RatingKey: id, Type: TypeMovie, GUIDs: []string{"example://movie/" + src + id}, Rating: Rated(rating)}
	}

	res, err := s.Write(ctx, src, Write{Items: []Item{item("a", 7), item("b", 6)}})
	require.NoError(t, err)
	require.Equal(t, Result{Source: src, Previous: 0, Revision: 1, Stored: 2}, res)
	_, err = s.ApplySection(ctx, section)
	require.NoError(t, err)

	res, err = s.Write(ctx, src, Write{Items: []Item{item("a", 7), item("b", 6)}})
	require.NoError(t, err)
	require.Equal(t, Result{Source: src, Previous: 1, Revision: 1, Unchanged: 2}, res, "told again as held: nothing is written and the revision stays")
	require.False(t, res.Changed())

	res, err = s.Write(ctx, src, Write{Items: []Item{item("a", 7.5)}})
	require.NoError(t, err)
	require.Equal(t, Result{Source: src, Previous: 1, Revision: 2, Stored: 1}, res)

	// A rating to more decimals than Plex shows is the same rating.
	res, err = s.Write(ctx, src, Write{Items: []Item{item("a", 7.5349)}})
	require.NoError(t, err)
	require.Equal(t, 1, res.Unchanged)

	res, err = s.Write(ctx, src, Write{Items: []Item{item("a", 7.5)}, Replace: true})
	require.NoError(t, err)
	require.Equal(t, Result{Source: src, Previous: 2, Revision: 3, Unchanged: 1, Deleted: 1}, res, "b was not in the replace")
	n, err := s.ApplySection(ctx, section)
	require.NoError(t, err)
	require.EqualValues(t, 1, n, "a's new rating; b is nobody's now")
	c, _ := ratings(t, conn, a)
	require.Equal(t, f(7.5), c)
	c, _ = ratings(t, conn, b)
	require.Equal(t, f(6), c, "a forgotten item's row keeps what it holds")

	res, err = s.Write(ctx, src, Write{Delete: []string{"a", "never-told"}})
	require.NoError(t, err)
	require.Equal(t, Result{Source: src, Previous: 3, Revision: 4, Deleted: 1}, res)

	// Another pusher's set is its own: a replace there forgets nothing here.
	mine, theirs := source(t), source(t)
	_, err = s.Write(ctx, mine, Write{Items: []Item{item("a", 7)}})
	require.NoError(t, err)
	res, err = s.Write(ctx, theirs, Write{Replace: true})
	require.NoError(t, err)
	require.Zero(t, res.Deleted)
	res, err = s.Write(ctx, mine, Write{Items: []Item{item("a", 7)}})
	require.NoError(t, err)
	require.Equal(t, 1, res.Unchanged)
}

// A guid two items name goes to the one that lists it earlier, then to the
// lower id, whatever order they were told in, and a guid is an item's only
// on a row of the item's type.
func TestAGuidTwoItemsNameGoesToOneOfThem(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	s := &Store{DB: conn}
	src := source(t)
	section := newSection(t, conn, "Mixed "+t.Name(), 1)
	shared := "plex://movie/" + src + "shared"
	row := newRow(t, conn, section, movie, shared, "Shared")
	tied := "plex://movie/" + src + "tied"
	tiedRow := newRow(t, conn, section, movie, tied, "Tied")
	asShow := newRow(t, conn, section, show, "example://x/"+src+"typed", "A show")

	_, err := s.Write(ctx, src, Write{Items: []Item{
		{RatingKey: "z-second", Type: TypeMovie, GUIDs: []string{"example://movie/" + src + "z", shared}, Rating: Rated(1)},
		{RatingKey: "a-first", Type: TypeMovie, GUIDs: []string{shared}, Rating: Rated(9)},
		{RatingKey: "m-tie", Type: TypeMovie, GUIDs: []string{"example://movie/" + src + "m", tied}, Rating: Rated(4)},
		{RatingKey: "b-tie", Type: TypeMovie, GUIDs: []string{"example://movie/" + src + "b", tied}, Rating: Rated(3)},
		{RatingKey: "typed", Type: TypeMovie, GUIDs: []string{"example://x/" + src + "typed"}, Rating: Rated(2)},
	}})
	require.NoError(t, err)
	n, err := s.ApplySection(ctx, section)
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	c, _ := ratings(t, conn, row)
	require.Equal(t, f(9), c, "the item listing the guid first")
	c, _ = ratings(t, conn, tiedRow)
	require.Equal(t, f(3), c, "listed equally early: the lower id")
	c, _ = ratings(t, conn, asShow)
	require.Nil(t, c, "a movie's extras are not written onto a show's row")

	// The one-row apply holds the same contest.
	refresh(t, conn, row)
	n, err = s.ApplyRow(ctx, section, row)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	c, _ = ratings(t, conn, row)
	require.Equal(t, f(9), c)
}

// Each kind of extra is told on its own: a field a document does not carry
// is not told, so the store keeps what it holds of it and a row's column
// nobody told of stays as Plex or its owner left it; null says the item
// has none. A pusher that knows one kind sends that kind.
func TestAFieldADocumentDoesNotCarryIsLeftAlone(t *testing.T) {
	conn := plexDB(t)
	ctx := context.Background()
	s := &Store{DB: conn}
	src := source(t)
	section := newSection(t, conn, "Movies "+t.Name(), 1)
	guid := "example://movie/" + src + "heat"
	row := newRow(t, conn, section, movie, guid, "Heat")
	_, err := conn.Exec(ctx, "UPDATE metadata_items SET rating = 5.5, audience_rating = 6.6 WHERE id = $1", row)
	require.NoError(t, err)
	tell := func(doc string) Result {
		t.Helper()
		var w Write
		require.NoError(t, json.Unmarshal([]byte(`{"items":[`+doc+`]}`), &w))
		res, err := s.Write(ctx, src, w)
		require.NoError(t, err)
		_, err = s.ApplySection(ctx, section)
		require.NoError(t, err)
		return res
	}
	item := `"ratingKey":"heat","type":"movie","guids":["` + guid + `"]`

	// Only the audience's rating is told: the critics' column is not ours.
	require.Equal(t, 1, tell(`{`+item+`,"audienceRating":8.3}`).Stored)
	c, a := ratings(t, conn, row)
	require.Equal(t, []*float64{f(5.5), f(8.3)}, []*float64{c, a})

	// Then only the critics': the audience's is kept as it was told.
	require.Equal(t, 1, tell(`{`+item+`,"rating":8.7}`).Stored)
	c, a = ratings(t, conn, row)
	require.Equal(t, []*float64{f(8.7), f(8.3)}, []*float64{c, a})

	// A document that tells neither changes nothing it holds.
	require.Equal(t, 1, tell(`{`+item+`}`).Unchanged)
	refresh(t, conn, row)
	_, err = s.ApplyRow(ctx, section, row)
	require.NoError(t, err)
	c, a = ratings(t, conn, row)
	require.Equal(t, []*float64{f(8.7), f(8.3)}, []*float64{c, a}, "both are still held, and put back after a refresh")

	// Null says there is none.
	require.Equal(t, 1, tell(`{`+item+`,"rating":null}`).Stored)
	c, a = ratings(t, conn, row)
	require.Nil(t, c)
	require.Equal(t, f(8.3), a)
}

// A document is written as it is read: a field not told is left out, one
// told as none is null.
func TestAnItemDocumentRoundTrips(t *testing.T) {
	in := Item{RatingKey: "heat", Type: TypeMovie, GUIDs: []string{"example://movie/heat"}, Rating: NotRated(), AudienceRating: Rated(8.3)}
	b, err := json.Marshal(in)
	require.NoError(t, err)
	require.JSONEq(t, `{"ratingKey":"heat","type":"movie","guids":["example://movie/heat"],"rating":null,"audienceRating":8.3}`, string(b))
	var out Item
	require.NoError(t, json.Unmarshal(b, &out))
	require.Equal(t, in, out)

	b, err = json.Marshal(Item{RatingKey: "heat", Type: TypeMovie, GUIDs: []string{"example://movie/heat"}})
	require.NoError(t, err)
	require.JSONEq(t, `{"ratingKey":"heat","type":"movie","guids":["example://movie/heat"]}`, string(b))
	var bare Item
	require.NoError(t, json.Unmarshal(b, &bare))
	require.False(t, bare.Rating.Told)
	require.False(t, bare.AudienceRating.Told)
}

// An invalid request stores nothing, and says which item and why.
func TestAnInvalidRequestStoresNothing(t *testing.T) {
	good := Item{RatingKey: "ok", Type: TypeMovie, GUIDs: []string{"example://movie/ok"}, Rating: Rated(7)}
	for name, tc := range map[string]struct {
		source string
		write  Write
		says   string
	}{
		"no ratingKey":      {"s", Write{Items: []Item{{Type: TypeMovie, GUIDs: []string{"a://b"}}}}, "no ratingKey"},
		"a long ratingKey":  {"s", Write{Items: []Item{{RatingKey: strings.Repeat("x", MaxIDBytes+1), Type: TypeMovie, GUIDs: []string{"a://b"}}}}, "longer than"},
		"twice":             {"s", Write{Items: []Item{good, good}}, "twice"},
		"an episode":        {"s", Write{Items: []Item{{RatingKey: "e", Type: "episode", GUIDs: []string{"a://b"}}}}, `type "episode"`},
		"no guid":           {"s", Write{Items: []Item{{RatingKey: "e", Type: TypeShow}}}, "0 guids"},
		"too many guids":    {"s", Write{Items: []Item{{RatingKey: "e", Type: TypeShow, GUIDs: make([]string, MaxGUIDs+1)}}}, "9 guids"},
		"not a guid":        {"s", Write{Items: []Item{{RatingKey: "e", Type: TypeShow, GUIDs: []string{"heat"}}}}, "not a guid"},
		"an edition's guid": {"s", Write{Items: []Item{{RatingKey: "e", Type: TypeMovie, GUIDs: []string{"plex://movie/x/edition/Final%20Cut"}}}}, "edition"},
		"a rating of 11":    {"s", Write{Items: []Item{{RatingKey: "e", Type: TypeMovie, GUIDs: []string{"a://b"}, Rating: Rated(11)}}}, "between 0 and 10"},
		"a negative rating": {"s", Write{Items: []Item{{RatingKey: "e", Type: TypeMovie, GUIDs: []string{"a://b"}, AudienceRating: Rated(-1)}}}, "audienceRating"},
		"an empty delete":   {"s", Write{Delete: []string{""}}, "delete 0"},
		"a bad source":      {"Not A Source", Write{Items: []Item{good}}, "source"},
	} {
		t.Run(name, func(t *testing.T) {
			// No database: an invalid request never reaches one.
			_, err := (&Store{}).Write(context.Background(), tc.source, tc.write)
			require.ErrorIs(t, err, ErrInvalid)
			require.ErrorContains(t, err, tc.says)
		})
	}
}

// The store's tables are made where they are missing and left as they are
// where they are not: every manager runs this at its start.
func TestEnsureIsSafeToRunAgain(t *testing.T) {
	conn := plexDB(t)
	require.NoError(t, (&Store{DB: conn}).Ensure(context.Background()))
}
