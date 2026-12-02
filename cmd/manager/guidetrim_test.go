package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexbootstrap "github.com/mediactl/clusterplex/pkg/plex/bootstrap"
	"github.com/mediactl/clusterplex/pkg/plex/guidebuild"
)

// trimListings is a day of two channels' XMLTV from start, an hour a slot,
// with every case a trim meets: a show whose first episodes are over and
// whose later ones are not, a show and a movie wholly over, a movie and an
// episode each aired once before the trim and once after, and a show that
// only starts later.
func trimListings(start time.Time) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n<tv>\n")
	b.WriteString(`<channel id="1001"><display-name>WABC</display-name></channel>` + "\n")
	b.WriteString(`<channel id="1003"><display-name>WNBC</display-name></channel>` + "\n")
	slot := func(ch string, from, to int, title, sub, num, extra string) {
		s := start.Add(time.Duration(from) * time.Hour).UTC().Format("20060102150405 -0700")
		e := start.Add(time.Duration(to) * time.Hour).UTC().Format("20060102150405 -0700")
		fmt.Fprintf(&b, `<programme start="%s" stop="%s" channel="%s"><title>%s</title>`, s, e, ch, title)
		if sub != "" {
			fmt.Fprintf(&b, `<sub-title>%s</sub-title>`, sub)
		}
		if num != "" {
			fmt.Fprintf(&b, `<episode-num system="xmltv_ns">%s</episode-num>`, num)
		}
		b.WriteString(extra + "</programme>\n")
	}
	// 1001: Evening Edition's season 2, an episode an hour for ten hours,
	// its eighth episode's slot given to a film's second showing.
	for i := range 10 {
		if i == 8 {
			slot("1001", i, i+1, "Heat", "", "", `<date>1995</date><category>Movie</category><category>Crime</category>`)
			continue
		}
		slot("1001", i, i+1, "Evening Edition", fmt.Sprintf("Part %d", i+1), fmt.Sprintf("1.%d.", i), `<category>News</category>`)
	}
	// 1003: a show and a film that are over by the trim, the first showings
	// of Heat and of Evening Edition's tenth part, then a show that is not.
	slot("1003", 0, 1, "Morning Gone", "One", "2.0.", `<category>Talk</category>`)
	slot("1003", 1, 2, "Morning Gone", "Two", "2.1.", `<category>Talk</category>`)
	slot("1003", 2, 3, "A Film That Is Over", "", "", `<date>1988</date><category>Movie</category>`)
	slot("1003", 3, 4, "Heat", "", "", `<date>1995</date><category>Movie</category><category>Crime</category>`)
	slot("1003", 4, 5, "Evening Edition", "Part 10", "1.9.", `<category>News</category>`)
	for i := 5; i < 10; i++ {
		slot("1003", i, i+1, "Late Show", fmt.Sprintf("Night %d", i), fmt.Sprintf("0.%d.", i), `<category>Comedy</category>`)
	}
	b.WriteString("</tv>\n")
	return b.String()
}

// guideRows reads a built guide as what a person or PMS can tell apart:
// each item by its type and guid with its parent's guid and its airing
// count, each airing by its item, channel and times, each tagging by its
// item and tag, and how many parts there are. Ids are a build's own.
func guideRows(t *testing.T, conn *pgx.Conn, schema string) map[string][]string {
	t.Helper()
	s := pgx.Identifier{schema}.Sanitize()
	out := map[string][]string{}
	for name, sql := range map[string]string{
		"items": `SELECT m.metadata_type || ' ' || m.guid || ' parent=' || coalesce(p.guid, '') || ' airings=' || coalesce(m.media_item_count, 0) || ' title=' || coalesce(m.title, '')
			FROM ` + s + `.metadata_items m LEFT JOIN ` + s + `.metadata_items p ON p.id = m.parent_id ORDER BY 1`,
		"airings": `SELECT m.guid || ' ch=' || coalesce(a.channel_id::text, '') || ' ' || a.begins_at || '-' || a.ends_at
			FROM ` + s + `.media_items a JOIN ` + s + `.metadata_items m ON m.id = a.metadata_item_id ORDER BY 1`,
		"taggings": `SELECT m.guid || ' ' || t.tag_type || ' ' || t.tag
			FROM ` + s + `.taggings g JOIN ` + s + `.metadata_items m ON m.id = g.metadata_item_id JOIN ` + s + `.tags t ON t.id = g.tag_id ORDER BY 1`,
		"parts":          `SELECT count(*)::text FROM ` + s + `.media_parts`,
		"orphan parts":   `SELECT count(*)::text FROM ` + s + `.media_parts p WHERE NOT EXISTS (SELECT 1 FROM ` + s + `.media_items a WHERE a.id = p.media_item_id)`,
		"orphan tagging": `SELECT count(*)::text FROM ` + s + `.taggings g WHERE NOT EXISTS (SELECT 1 FROM ` + s + `.metadata_items m WHERE m.id = g.metadata_item_id)`,
	} {
		rows, err := conn.Query(context.Background(), sql)
		require.NoError(t, err, name)
		list, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err, name)
		out[name] = list
	}
	return out
}

// buildAt installs g's guide as a build at now writes it from body.
func buildAt(t *testing.T, conn *pgx.Conn, g plexbootstrap.Guide, body string, now time.Time) {
	t.Helper()
	in, err := readXMLTV([]byte(body), map[string]string{"1001": "1001", "1003": "1003"}, now)
	require.NoError(t, err)
	var stats guidebuild.Stats
	require.NoError(t, plexbootstrap.InstallBuilt(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil)), conn, "plex", g,
		buildFuncAt(&in, &stats, func() time.Time { return now })))
}

// TestATrimmedGuideIsTheGuideBuiltThen: a guide built from a day's listings
// and trimmed of what was over six hours on is, row for row, the guide a
// build six hours on writes from the same listings. The builder is the
// oracle: it leaves out an airing over at its clock and plans no item for
// one, and counts an item's airings as PMS's own XMLTV load does.
func TestATrimmedGuideIsTheGuideBuiltThen(t *testing.T) {
	db := libraryDatabase(t)
	conn := guideConn(t, db.DSN())
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	body := trimListings(start)
	built := start.Add(-10 * time.Minute)
	then := start.Add(6 * time.Hour)

	trimmed := plexbootstrap.Guide{Provider: guidebuild.ProviderXMLTV, DVR: testDVR}
	fresh := plexbootstrap.Guide{Provider: guidebuild.ProviderXMLTV, DVR: "2BFE08C9-0f6e-4c0b-9d2a-5d0b3c2a1f00"}
	buildAt(t, conn, trimmed, body, built)
	buildAt(t, conn, fresh, body, then)
	before := guideRows(t, conn, trimmed.Schema())
	want := guideRows(t, conn, fresh.Schema())
	require.Len(t, before["airings"], 20, "every listing of the day is in the first build")

	var n guidebuild.Trimmed
	ran, err := plexbootstrap.InBuiltGuide(ctx, conn, trimmed.Schema(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = guidebuild.Trim(ctx, tx, trimmed.Schema(), then)
		return err
	})
	require.NoError(t, err)
	require.True(t, ran)
	// Six hours of each channel: twelve airings. The items with nothing
	// left: Evening Edition's parts 1 to 6, Morning Gone's two episodes,
	// its season and the show, and the film that is over.
	assert.Equal(t, guidebuild.Trimmed{Airings: 12, Items: int64(len(before["items"]) - len(want["items"]))}, n)

	got := guideRows(t, conn, trimmed.Schema())
	for _, name := range []string{"items", "airings", "taggings", "parts", "orphan parts", "orphan tagging"} {
		assert.Equal(t, want[name], got[name], name)
	}
	assert.Equal(t, []string{"0"}, got["orphan parts"])
	assert.Equal(t, []string{"0"}, got["orphan tagging"])
	// Heat and Evening Edition's tenth part aired on 1003 before the trim
	// and air on 1001 after it: they, and the show, are no longer tagged
	// with 1003, though the build that wrote them tagged all three.
	for _, gone := range []string{"tv.plex.xmltv://movie/Heat 310 1003 WNBC", "tv.plex.xmltv://show/Evening%20Edition 310 1003 WNBC"} {
		assert.Contains(t, before["taggings"], gone)
		assert.NotContains(t, got["taggings"], gone)
	}

	// A second trim at the same time finds nothing; one past the last
	// listing empties the guide of airings and items alike.
	ran, err = plexbootstrap.InBuiltGuide(ctx, conn, trimmed.Schema(), func(ctx context.Context, tx pgx.Tx) error {
		n, err = guidebuild.Trim(ctx, tx, trimmed.Schema(), then)
		return err
	})
	require.NoError(t, err)
	require.True(t, ran)
	assert.Equal(t, guidebuild.Trimmed{}, n)
	_, err = plexbootstrap.InBuiltGuide(ctx, conn, trimmed.Schema(), func(ctx context.Context, tx pgx.Tx) error {
		n, err = guidebuild.Trim(ctx, tx, trimmed.Schema(), start.Add(24*time.Hour))
		return err
	})
	require.NoError(t, err)
	after := guideRows(t, conn, trimmed.Schema())
	assert.Empty(t, after["airings"])
	assert.Empty(t, after["items"])
	assert.Empty(t, after["taggings"])
}

// TestTheWriterTrimsAheadOfPMSsPurge: a pass takes out what has been over
// for PMS's three hours less the writer's lead, so the purge PMS runs
// after it finds nothing of its own to take; a guide whose lock a build
// holds is left for the next pass, and a guide PMS loaded is never
// touched.
func TestTheWriterTrimsAheadOfPMSsPurge(t *testing.T) {
	db := libraryDatabase(t)
	m := xmltvHolder(t)
	m.Config.Postgres = db
	conn := guideConn(t, db.DSN())
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	g := plexbootstrap.Guide{Provider: guidebuild.ProviderXMLTV, DVR: testDVR}
	buildAt(t, conn, g, trimListings(start), start.Add(-10*time.Minute))
	schema := pgx.Identifier{g.Schema()}.Sanitize()
	overFor := func(d time.Duration, at time.Time) int {
		return one(t, conn, fmt.Sprintf("SELECT count(*) FROM %s.media_items WHERE ends_at <= %d", schema, at.Add(-d).Unix()))
	}

	// Four hours in: the two airings of the first hour have been over for
	// three hours, and the two of the second for two.
	now := start.Add(4 * time.Hour)
	require.Equal(t, 2, overFor(pmsKeepsAired, now), "what PMS's purge would take")

	// A build holds the guide: nothing is trimmed, and nothing is wrong.
	other := guideConn(t, db.DSN())
	_, err := other.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", "clusterplex-guide-"+g.Schema())
	require.NoError(t, err)
	trimmed, err := m.trimBuiltGuidesOnce(ctx, now)
	require.NoError(t, err)
	assert.Empty(t, trimmed, "a held guide waits for the next pass")
	assert.Equal(t, 20, one(t, conn, "SELECT count(*) FROM "+schema+".media_items"))
	_, err = other.Exec(ctx, "SELECT pg_advisory_unlock(hashtext($1))", "clusterplex-guide-"+g.Schema())
	require.NoError(t, err)

	trimmed, err = m.trimBuiltGuidesOnce(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, int64(2), trimmed[g.Schema()].Airings, "the first hour's two")
	assert.Zero(t, overFor(pmsKeepsAired, now), "PMS's purge finds nothing")
	assert.Zero(t, overFor(pmsKeepsAired, now.Add(guideTrimEvery+time.Minute)), "nor at its next, should the writer's next pass be late")
	assert.Equal(t, 2, overFor(2*time.Hour, now), "what has been over for less stays, as PMS keeps it")

	// A guide that is PMS's own load is its to purge: the same rows under
	// a load's comment are left alone.
	_, err = conn.Exec(ctx, "COMMENT ON SCHEMA "+schema+" IS 'clusterplex: copied from a load'")
	require.NoError(t, err)
	trimmed, err = m.trimBuiltGuidesOnce(ctx, start.Add(48*time.Hour))
	require.NoError(t, err)
	assert.Empty(t, trimmed)
	assert.Equal(t, 18, one(t, conn, "SELECT count(*) FROM "+schema+".media_items"))
}

func TestTheTrimIsOnWithABuiltGuideUnlessTurnedOff(t *testing.T) {
	off := false
	for name, c := range map[string]struct {
		lt   LiveTVConfig
		want bool
	}{
		"PMS writes every guide":       {LiveTVConfig{Enabled: true, CloudGuide: CloudGuidePMS, XMLTVGuide: XMLTVGuidePMS}, false},
		"the managers build the XMLTV": {LiveTVConfig{Enabled: true, CloudGuide: CloudGuidePMS, XMLTVGuide: XMLTVGuideManager}, true},
		"the managers build the cloud": {LiveTVConfig{Enabled: true, CloudGuide: CloudGuideManager, XMLTVGuide: XMLTVGuidePMS}, true},
		"turned off":                   {LiveTVConfig{Enabled: true, XMLTVGuide: XMLTVGuideManager, TrimAired: &off}, false},
		"no Live TV":                   {LiveTVConfig{XMLTVGuide: XMLTVGuideManager}, false},
	} {
		assert.Equal(t, c.want, c.lt.TrimsAired(), name)
	}
}
