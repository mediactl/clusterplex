// Package feed reads what each account played, marked and rated out of
// Plex's own tables, past a cursor: the activity clustarr's recommender is
// built from (its recommender design, 2026-12-16, §8). Plex's API answers
// ratings and watched flags only for the token's own account; its
// metadata_item_views and metadata_item_settings hold them for everyone.
//
// It only reads. A page is the plays and marks with an id past the
// cursor's, the settings rows (rating, play count, stopping point) changed
// since the cursor's, and how many episodes Plex holds of each show the
// page names, so a caller can tell a series watched through from one
// begun. Live TV, trailers and extras are left out: only Plex's own items
// (plex://movie, show, season and episode guids) are answered.
package feed

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	// DefaultLimit and MaxLimit bound the rows of each kind on a page.
	DefaultLimit = 500
	MaxLimit     = 5000
)

// The item types a row names.
const (
	TypeMovie   = "movie"
	TypeShow    = "show"
	TypeSeason  = "season"
	TypeEpisode = "episode"
)

// ErrCursor is a cursor that does not read.
var ErrCursor = errors.New("feed: the cursor does not read")

// Querier is what the feed needs of the library database.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Cursor is a place in both tables: the last view row read, and the last
// settings row by its change counter and, for rows of one count, its id.
// The zero Cursor is the start.
type Cursor struct {
	View    int64
	Changed int64
	Setting int64
}

// String is the cursor as a page answers it: "v<view>.s<changed>.<id>".
func (c Cursor) String() string {
	return "v" + strconv.FormatInt(c.View, 10) + ".s" + strconv.FormatInt(c.Changed, 10) + "." + strconv.FormatInt(c.Setting, 10)
}

// ParseCursor reads String's form; "" is the start.
func ParseCursor(s string) (Cursor, error) {
	var c Cursor
	if s == "" {
		c.Changed = -1
		return c, nil
	}
	v, rest, ok := strings.Cut(s, ".s")
	if !ok || !strings.HasPrefix(v, "v") {
		return c, ErrCursor
	}
	changed, setting, ok := strings.Cut(rest, ".")
	if !ok {
		return c, ErrCursor
	}
	var err error
	if c.View, err = strconv.ParseInt(v[1:], 10, 64); err != nil {
		return c, ErrCursor
	}
	if c.Changed, err = strconv.ParseInt(changed, 10, 64); err != nil {
		return c, ErrCursor
	}
	if c.Setting, err = strconv.ParseInt(setting, 10, 64); err != nil {
		return c, ErrCursor
	}
	return c, nil
}

// View is one play or mark.
type View struct {
	ID int64 `json:"id"`
	// Account is the account's id on this server: 1 is the owner, anyone
	// else their plex.tv id.
	Account int64 `json:"account"`
	// GUID is the item's, plex://movie/<id> or plex://episode/<id>; Type
	// says which.
	GUID string `json:"guid"`
	Type string `json:"type"`
	// Show is an episode's show's guid, "" when Plex no longer holds the
	// episode; Season and Episode its numbers, -1 when unknown.
	Show    string `json:"show,omitempty"`
	Season  int32  `json:"season"`
	Episode int32  `json:"episode"`
	// ViewedAt is in seconds since the epoch.
	ViewedAt int64 `json:"viewedAt"`
	// Marked is a title marked as watched, not played.
	Marked bool `json:"marked,omitempty"`
}

// Setting is one account's standing with one item.
type Setting struct {
	Account int64  `json:"account"`
	GUID    string `json:"guid"`
	Type    string `json:"type"`
	// Show, Season and Episode are an episode's, as a View's; a season's
	// Show is its show.
	Show    string `json:"show,omitempty"`
	Season  int32  `json:"season"`
	Episode int32  `json:"episode"`
	// Rating is the account's own, 0 to 10; nil when it gave none.
	Rating  *float64 `json:"rating,omitempty"`
	RatedAt int64    `json:"ratedAt,omitempty"`
	// ViewOffset is where it stopped and Duration the item's length, both
	// in milliseconds; ViewCount how often it played it through.
	ViewOffset   int64 `json:"viewOffset,omitempty"`
	Duration     int64 `json:"duration,omitempty"`
	ViewCount    int32 `json:"viewCount,omitempty"`
	LastViewedAt int64 `json:"lastViewedAt,omitempty"`
	ChangedAt    int64 `json:"changedAt"`
}

// Season is how many episodes with a file Plex holds of one season, an
// episode two sections hold counted once, and when the first of them was
// added (0 when Plex does not say).
type Season struct {
	Season   int32 `json:"season"`
	Episodes int32 `json:"episodes"`
	AddedAt  int64 `json:"addedAt,omitempty"`
}

// Show is what Plex holds of a show a page names.
type Show struct {
	GUID    string   `json:"guid"`
	Seasons []Season `json:"seasons"`
}

// Page is one read.
type Page struct {
	// Cursor is where the next read starts.
	Cursor   string    `json:"cursor"`
	Views    []View    `json:"views"`
	Settings []Setting `json:"settings"`
	Shows    []Show    `json:"shows"`
	// More says a table had more rows than the limit: read again.
	More bool `json:"more,omitempty"`
}

// typeOf is the item type a guid of Plex's names, "" for any other.
func typeOf(guid string) string {
	rest, ok := strings.CutPrefix(guid, "plex://")
	if !ok {
		return ""
	}
	t, _, _ := strings.Cut(rest, "/")
	switch t {
	case TypeMovie, TypeShow, TypeSeason, TypeEpisode:
		return t
	}
	return ""
}

const viewsSQL = `
SELECT v.id, v.account_id, v.guid, coalesce(v.parent_index, -1), coalesce(v.index, -1),
       coalesce(v.viewed_at, 0), coalesce(v.view_type, 0),
       coalesce(nullif(v.grandparent_guid, ''), sh.guid, '')
FROM metadata_item_views v
LEFT JOIN LATERAL (
	SELECT g.guid FROM metadata_items e
	JOIN metadata_items s ON s.id = e.parent_id
	JOIN metadata_items g ON g.id = s.parent_id
	WHERE e.guid = v.guid ORDER BY e.id LIMIT 1
) sh ON v.metadata_type = 4 AND coalesce(v.grandparent_guid, '') = ''
WHERE v.id > $1 AND v.account_id > 0 AND ($3 = 0 OR v.account_id = $3)
  AND (v.guid LIKE 'plex://movie/%' OR v.guid LIKE 'plex://episode/%')
ORDER BY v.id LIMIT $2`

const settingsSQL = `
SELECT s.id, s.account_id, s.guid, s.rating, coalesce(s.last_rated_at, 0), coalesce(s.view_offset, 0),
       coalesce(s.view_count, 0), coalesce(s.last_viewed_at, 0), coalesce(s.changed_at, 0),
       coalesce(mi.duration, 0), coalesce(mi.idx, -1), coalesce(mi.pidx, -1),
       coalesce(mi.pguid, ''), coalesce(mi.gguid, '')
FROM metadata_item_settings s
LEFT JOIN LATERAL (
	SELECT m.duration, m.index AS idx, p.index AS pidx, p.guid AS pguid, g.guid AS gguid
	FROM metadata_items m
	LEFT JOIN metadata_items p ON p.id = m.parent_id
	LEFT JOIN metadata_items g ON g.id = p.parent_id
	WHERE m.guid = regexp_replace(s.guid, '/edition/.*$', '')
	ORDER BY m.id LIMIT 1
) mi ON true
WHERE (coalesce(s.changed_at, 0), s.id) > ($1, $2) AND s.account_id > 0 AND ($4 = 0 OR s.account_id = $4)
  AND s.guid LIKE 'plex://%'
ORDER BY coalesce(s.changed_at, 0), s.id LIMIT $3`

const showsSQL = `
SELECT g.guid, coalesce(s.index, -1), count(DISTINCT e.index), coalesce(min(e.added_at), 0)
FROM metadata_items g
JOIN metadata_items s ON s.parent_id = g.id AND s.deleted_at IS NULL
JOIN metadata_items e ON e.parent_id = s.id AND e.deleted_at IS NULL
WHERE g.guid = ANY($1) AND g.metadata_type = 2 AND g.deleted_at IS NULL AND e.metadata_type = 4
  AND EXISTS (SELECT 1 FROM media_items mi WHERE mi.metadata_item_id = e.id AND mi.deleted_at IS NULL)
GROUP BY 1, 2 ORDER BY 1, 2`

// Read answers the page after the cursor: at most limit rows of each
// table, for account alone when it is not 0.
func Read(ctx context.Context, q Querier, after Cursor, account int64, limit int) (Page, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	page := Page{Views: []View{}, Settings: []Setting{}, Shows: []Show{}}
	next := after
	shows := map[string]bool{}

	rows, err := q.Query(ctx, viewsSQL, after.View, limit+1, account)
	if err != nil {
		return page, fmt.Errorf("feed: the views: %w", err)
	}
	for rows.Next() {
		var (
			v        View
			viewType int32
		)
		if err := rows.Scan(&v.ID, &v.Account, &v.GUID, &v.Season, &v.Episode, &v.ViewedAt, &viewType, &v.Show); err != nil {
			rows.Close()
			return page, fmt.Errorf("feed: a view: %w", err)
		}
		if len(page.Views) == limit {
			page.More = true
			break
		}
		v.Type = typeOf(v.GUID)
		v.Marked = viewType == 1
		if v.Type != TypeEpisode {
			v.Show, v.Season, v.Episode = "", -1, -1
		} else if v.Show != "" {
			shows[v.Show] = true
		}
		page.Views = append(page.Views, v)
		next.View = v.ID
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("feed: the views: %w", err)
	}

	rows, err = q.Query(ctx, settingsSQL, after.Changed, after.Setting, limit+1, account)
	if err != nil {
		return page, fmt.Errorf("feed: the settings: %w", err)
	}
	for rows.Next() {
		var (
			s            Setting
			id           int64
			rating       *float64
			idx, pidx    int32
			pguid, gguid string
		)
		if err := rows.Scan(&id, &s.Account, &s.GUID, &rating, &s.RatedAt, &s.ViewOffset,
			&s.ViewCount, &s.LastViewedAt, &s.ChangedAt, &s.Duration, &idx, &pidx, &pguid, &gguid); err != nil {
			rows.Close()
			return page, fmt.Errorf("feed: a setting: %w", err)
		}
		if len(page.Settings) == limit {
			page.More = true
			break
		}
		next.Changed, next.Setting = s.ChangedAt, id
		s.Type = typeOf(s.GUID)
		if s.Type == "" {
			continue
		}
		// An edition's settings are kept under the film's guid with the
		// edition named after it; the film is what was watched.
		s.GUID, _, _ = strings.Cut(s.GUID, "/edition/")
		if rating != nil && *rating > 0 {
			s.Rating = rating
		} else {
			s.RatedAt = 0
		}
		s.Season, s.Episode = -1, -1
		switch s.Type {
		case TypeEpisode:
			s.Show, s.Season, s.Episode = gguid, pidx, idx
		case TypeSeason:
			s.Show, s.Season = pguid, idx
		}
		if s.Type != TypeMovie {
			s.Duration = 0
		}
		if s.Show != "" {
			shows[s.Show] = true
		}
		page.Settings = append(page.Settings, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("feed: the settings: %w", err)
	}

	if len(shows) > 0 {
		guids := make([]string, 0, len(shows))
		for g := range shows {
			guids = append(guids, g)
		}
		slices.Sort(guids)
		rows, err = q.Query(ctx, showsSQL, guids)
		if err != nil {
			return page, fmt.Errorf("feed: the shows: %w", err)
		}
		for rows.Next() {
			var (
				guid   string
				season Season
				count  int64
			)
			if err := rows.Scan(&guid, &season.Season, &count, &season.AddedAt); err != nil {
				rows.Close()
				return page, fmt.Errorf("feed: a show: %w", err)
			}
			season.Episodes = int32(min(count, 1<<30))
			if n := len(page.Shows); n > 0 && page.Shows[n-1].GUID == guid {
				page.Shows[n-1].Seasons = append(page.Shows[n-1].Seasons, season)
				continue
			}
			page.Shows = append(page.Shows, Show{GUID: guid, Seasons: []Season{season}})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return page, fmt.Errorf("feed: the shows: %w", err)
		}
	}
	page.Cursor = next.String()
	return page, nil
}
