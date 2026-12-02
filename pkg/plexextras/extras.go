// Package plexextras keeps what Plex holds of an item that no metadata
// agent can set, as whoever knows it told cluster-plex, and writes it onto
// Plex's rows (the 2026-12-02 pushed-item-extras design). Today that is a
// movie's and a show's two sortable ratings: metadata_items.rating and
// audience_rating, which PMS fills from no custom provider and sets back
// to NULL at every metadata refresh of the item (a stock PMS
// 1.43.5.11079, 2026-11-27).
//
// The package names no pusher. An item is found by the guids its rows may
// carry, which the pusher sends; what the pusher is, and where it reads
// its ratings, is not known here.
package plexextras

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// Limits on what one item, and one request, may carry.
const (
	MaxIDBytes   = 128
	MaxGUIDs     = 8
	MaxGUIDBytes = 256
	// DefaultSource is the set a pusher that names none writes.
	DefaultSource = "default"
)

// The item types an extra may be told of, as the API spells them and as
// metadata_items.metadata_type numbers them.
const (
	TypeMovie = "movie"
	TypeShow  = "show"
)

var typeNumbers = map[string]int{TypeMovie: 1, TypeShow: 2}

// editionMarker joins a movie's guid and its edition in the guid PMS
// stores for an edition's row (plexproject.EditionGUID): the row is the
// movie's all the same.
const editionMarker = "/edition/"

var sourcePattern = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)

// ErrInvalid is a request cluster-plex stores nothing of: the error names
// the item and what is wrong with it.
var ErrInvalid = errors.New("plexextras: invalid")

// Item is what a pusher tells of one movie or show: the metadata document
// a provider answers for the item, cut down to what finds its rows, and
// extended with what Plex takes from no provider. The field names are the
// provider's and Plex's own where they have one.
//
// Every field past the three that name the item is told on its own:
// absent, it is not told and what the store holds of it stays; null, the
// item has none; otherwise the value. So a pusher may send one kind of
// extra without knowing the others.
type Item struct {
	// RatingKey is the pusher's own name for the item, opaque here: what
	// its provider answers as the item's ratingKey.
	RatingKey string `json:"ratingKey"`
	// Type is TypeMovie or TypeShow.
	Type string `json:"type"`
	// GUIDs are the guids a Plex row of the item may carry: the guid the
	// provider answers for it, and any other form a row may still hold. A
	// row is the item's when its guid, less any edition, is one of them; a
	// guid two items name goes to the one that lists it earlier.
	GUIDs []string `json:"guids"`
	// Rating and AudienceRating are Plex's two sortable ratings, points
	// out of ten kept to one decimal. Null or 0 is none, which Plex's row
	// holds as NULL.
	Rating         Points `json:"rating,omitzero"`
	AudienceRating Points `json:"audienceRating,omitzero"`
}

// Points is a rating field of an item document: not told (the zero value),
// told as none, or told as points out of ten.
type Points struct {
	// Told is false for a field the document does not carry.
	Told bool
	// Value is the rating; 0 is none.
	Value float64
}

// Rated is a rating told as v points; NotRated one told as none.
func Rated(v float64) Points { return Points{Told: true, Value: v} }

// NotRated is a rating told as none.
func NotRated() Points { return Points{Told: true} }

// IsZero reports a field that was not told, which a document leaves out.
func (p Points) IsZero() bool { return !p.Told }

// UnmarshalJSON reads a field the document carries: null is none.
func (p *Points) UnmarshalJSON(b []byte) error {
	*p = Points{Told: true}
	if string(b) == "null" {
		return nil
	}
	return json.Unmarshal(b, &p.Value)
}

// MarshalJSON writes a told field; none is null.
func (p Points) MarshalJSON() ([]byte, error) {
	if !p.Told || p.Value == 0 {
		return []byte("null"), nil
	}
	return json.Marshal(p.Value)
}

// Write is one request: the items to keep, the ids to forget, and whether
// everything of the source the request does not carry is forgotten too.
type Write struct {
	Items   []Item   `json:"items"`
	Delete  []string `json:"delete,omitempty"`
	Replace bool     `json:"-"`
}

// Result is what a write did to the store.
type Result struct {
	Source string `json:"source"`
	// Previous is the source's revision before the write and Revision the
	// one after: the count of its writes that changed something. A pusher
	// that sees a Previous other than the Revision it was last answered
	// knows the store is not what it left, and sends everything again.
	Previous int64 `json:"previous"`
	Revision int64 `json:"revision"`
	// Stored counts the items written because they were new or what was
	// told of them differed, Unchanged those already held as told,
	// Deleted those forgotten.
	Stored    int `json:"stored"`
	Unchanged int `json:"unchanged"`
	Deleted   int `json:"deleted"`
}

// Changed reports whether the write changed what the store holds.
func (r Result) Changed() bool { return r.Stored > 0 || r.Deleted > 0 }

// ValidSource reports whether s may name a pusher's set.
func ValidSource(s string) bool { return sourcePattern.MatchString(s) }

// row is an Item as the store keeps it: a rating in tenths, 0 for none,
// nil for one the document did not tell.
type row struct {
	ID       string   `json:"id"`
	ItemType int      `json:"item_type"`
	GUIDs    []string `json:"guids"`
	Critic   *int     `json:"critic"`
	Audience *int     `json:"audience"`
}

// rows validates a write's items and answers them as the store keeps them.
func rows(items []Item) ([]row, error) {
	out := make([]row, 0, len(items))
	seen := make(map[string]bool, len(items))
	for i, it := range items {
		name := fmt.Sprintf("item %d (%q)", i, it.RatingKey)
		switch {
		case it.RatingKey == "":
			return nil, fmt.Errorf("%w: item %d has no ratingKey", ErrInvalid, i)
		case len(it.RatingKey) > MaxIDBytes:
			return nil, fmt.Errorf("%w: item %d: its ratingKey is longer than %d bytes", ErrInvalid, i, MaxIDBytes)
		case seen[it.RatingKey]:
			return nil, fmt.Errorf("%w: %s is in the request twice", ErrInvalid, name)
		case typeNumbers[it.Type] == 0:
			return nil, fmt.Errorf("%w: %s: type %q is not %s or %s", ErrInvalid, name, it.Type, TypeMovie, TypeShow)
		case len(it.GUIDs) == 0 || len(it.GUIDs) > MaxGUIDs:
			return nil, fmt.Errorf("%w: %s: it names %d guids; 1 to %d are allowed", ErrInvalid, name, len(it.GUIDs), MaxGUIDs)
		}
		seen[it.RatingKey] = true
		guids := make([]string, 0, len(it.GUIDs))
		for _, g := range it.GUIDs {
			switch {
			case len(g) > MaxGUIDBytes:
				return nil, fmt.Errorf("%w: %s: a guid is longer than %d bytes", ErrInvalid, name, MaxGUIDBytes)
			case !strings.Contains(g, "://") || strings.HasPrefix(g, "://") || strings.HasSuffix(g, "://"):
				return nil, fmt.Errorf("%w: %s: %q is not a guid (scheme://id)", ErrInvalid, name, g)
			case strings.Contains(g, editionMarker):
				return nil, fmt.Errorf("%w: %s: %q names an edition; a movie's editions are found under its own guid", ErrInvalid, name, g)
			}
			guids = append(guids, g)
		}
		critic, err := tenths(it.Rating)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: rating: %v", ErrInvalid, name, err)
		}
		audience, err := tenths(it.AudienceRating)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: audienceRating: %v", ErrInvalid, name, err)
		}
		out = append(out, row{ID: it.RatingKey, ItemType: typeNumbers[it.Type], GUIDs: guids, Critic: critic, Audience: audience})
	}
	return out, nil
}

// tenths is a told rating out of ten in tenths of a point, 0 for none; nil
// for one that was not told.
func tenths(p Points) (*int, error) {
	if !p.Told {
		return nil, nil
	}
	if math.IsNaN(p.Value) || p.Value < 0 || p.Value > 10 {
		return nil, fmt.Errorf("%v is not between 0 and 10", p.Value)
	}
	t := int(math.Round(p.Value * 10))
	return &t, nil
}

// Beginner opens a transaction: the manager's pool, or a test's connection.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Store is the pushed extras in cluster-plex's own schema of Plex's
// database, and the writer of the rows they belong on.
type Store struct {
	DB Beginner

	mu      sync.Mutex
	ensured bool
}

// ready creates the store's tables before its first use, and tries again
// at the next use while that has not succeeded: the manager opens its pool
// before the database need be answering.
func (s *Store) ready(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ensured {
		return nil
	}
	if err := s.Ensure(ctx); err != nil {
		return err
	}
	s.ensured = true
	return nil
}

const (
	itemsTable   = "clusterplex.item_extras"
	sourcesTable = "clusterplex.item_extras_sources"
)

// Ensure creates the store's tables where they are missing.
func (s *Store) Ensure(ctx context.Context) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, q := range []string{
		"CREATE SCHEMA IF NOT EXISTS clusterplex",
		`CREATE TABLE IF NOT EXISTS ` + sourcesTable + ` (
			source text PRIMARY KEY,
			revision bigint NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS ` + itemsTable + ` (
			source text NOT NULL,
			id text NOT NULL,
			item_type integer NOT NULL,
			guids text[] NOT NULL,
			critic integer,
			audience integer,
			updated_at timestamptz NOT NULL DEFAULT now(),
			PRIMARY KEY (source, id))`,
		`CREATE INDEX IF NOT EXISTS item_extras_guids ON ` + itemsTable + ` USING gin (guids)`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return fmt.Errorf("plexextras: create the store: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// Write stores a request for a source in one transaction, under the
// source's row lock: all of it or, when an item is invalid ([ErrInvalid])
// or the database fails, none.
func (s *Store) Write(ctx context.Context, source string, w Write) (Result, error) {
	res := Result{Source: source}
	if !ValidSource(source) {
		return res, fmt.Errorf("%w: source %q is not 1 to 63 of a-z, 0-9 and -", ErrInvalid, source)
	}
	keep, err := rows(w.Items)
	if err != nil {
		return res, err
	}
	for i, id := range w.Delete {
		if id == "" || len(id) > MaxIDBytes {
			return res, fmt.Errorf("%w: delete %d is not a ratingKey", ErrInvalid, i)
		}
	}
	doc, err := json.Marshal(keep)
	if err != nil {
		return res, err
	}
	if err := s.ready(ctx); err != nil {
		return res, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO `+sourcesTable+` (source) VALUES ($1) ON CONFLICT DO NOTHING`, source); err != nil {
		return res, fmt.Errorf("plexextras: source %s: %w", source, err)
	}
	if err := tx.QueryRow(ctx, `SELECT revision FROM `+sourcesTable+` WHERE source = $1 FOR UPDATE`, source).Scan(&res.Previous); err != nil {
		return res, fmt.Errorf("plexextras: source %s: %w", source, err)
	}
	res.Revision = res.Previous

	if len(keep) > 0 {
		// One statement for the batch. A rating the document did not tell
		// (NULL) keeps what is held, and an item that ends as it was held
		// is not written, so the statement counts the ones that changed.
		tag, err := tx.Exec(ctx, `INSERT INTO `+itemsTable+` AS x (source, id, item_type, guids, critic, audience)
			SELECT $1, i.id, i.item_type,
			       ARRAY(SELECT g.guid FROM jsonb_array_elements_text(i.guids) WITH ORDINALITY AS g(guid, ord) ORDER BY g.ord),
			       i.critic, i.audience
			FROM jsonb_to_recordset($2::jsonb) AS i(id text, item_type integer, guids jsonb, critic integer, audience integer)
			ON CONFLICT (source, id) DO UPDATE
			SET item_type = EXCLUDED.item_type, guids = EXCLUDED.guids,
			    critic = COALESCE(EXCLUDED.critic, x.critic),
			    audience = COALESCE(EXCLUDED.audience, x.audience), updated_at = now()
			WHERE (x.item_type, x.guids, x.critic, x.audience)
			      IS DISTINCT FROM (EXCLUDED.item_type, EXCLUDED.guids,
			                        COALESCE(EXCLUDED.critic, x.critic), COALESCE(EXCLUDED.audience, x.audience))`,
			source, string(doc))
		if err != nil {
			return res, fmt.Errorf("plexextras: store %d items of %s: %w", len(keep), source, err)
		}
		res.Stored = int(tag.RowsAffected())
		res.Unchanged = len(keep) - res.Stored
	}
	if len(w.Delete) > 0 {
		tag, err := tx.Exec(ctx, `DELETE FROM `+itemsTable+` WHERE source = $1 AND id = ANY($2::text[])`, source, w.Delete)
		if err != nil {
			return res, fmt.Errorf("plexextras: forget items of %s: %w", source, err)
		}
		res.Deleted += int(tag.RowsAffected())
	}
	if w.Replace {
		ids := make([]string, 0, len(keep))
		for _, k := range keep {
			ids = append(ids, k.ID)
		}
		tag, err := tx.Exec(ctx, `DELETE FROM `+itemsTable+` WHERE source = $1 AND NOT (id = ANY($2::text[]))`, source, ids)
		if err != nil {
			return res, fmt.Errorf("plexextras: replace the items of %s: %w", source, err)
		}
		res.Deleted += int(tag.RowsAffected())
	}
	if res.Changed() {
		res.Revision++
		if _, err := tx.Exec(ctx, `UPDATE `+sourcesTable+` SET revision = $2 WHERE source = $1`, source, res.Revision); err != nil {
			return res, fmt.Errorf("plexextras: source %s: %w", source, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return res, fmt.Errorf("plexextras: store the items of %s: %w", source, err)
	}
	return res, nil
}

// apply writes the stored ratings onto the rows they belong on. The inner
// query gives each guid to the one item that wins it: the item listing it
// earliest, then the lower source and ratingKey, so two items naming one
// guid never write a row against each other. A row is an item's when its
// guid, less any edition, is one the item names and its type is the
// item's. A rating the item was never told of leaves the row's column as
// it is; only a row that differs in a told one is written, so a pass that
// finds every row as it should be writes nothing. A row no stored item
// names is not the store's to rate and is left alone.
//
// The two %s narrow the stored items and the rows (a section's one item,
// for the refresh hook); their parameters follow $1, the section.
const applySQL = `UPDATE metadata_items m
	SET rating = CASE WHEN w.told_critic THEN w.critic ELSE m.rating END,
	    audience_rating = CASE WHEN w.told_audience THEN w.audience ELSE m.audience_rating END
	FROM (
		SELECT DISTINCT ON (g.guid, x.item_type) g.guid, x.item_type,
		       x.critic IS NOT NULL AS told_critic, NULLIF(x.critic, 0)::float8 / 10 AS critic,
		       x.audience IS NOT NULL AS told_audience, NULLIF(x.audience, 0)::float8 / 10 AS audience
		FROM ` + itemsTable + ` x CROSS JOIN LATERAL unnest(x.guids) WITH ORDINALITY AS g(guid, ord)
		%s
		ORDER BY g.guid, x.item_type, g.ord, x.source, x.id
	) w
	WHERE m.library_section_id = $1 AND m.metadata_type = w.item_type AND m.deleted_at IS NULL
	AND split_part(m.guid, '` + editionMarker + `', 1) = w.guid %s
	AND ((w.told_critic AND m.rating IS DISTINCT FROM w.critic)
	     OR (w.told_audience AND m.audience_rating IS DISTINCT FROM w.audience))`

// ApplySection makes the extras of every row of the section that a stored
// item names what the store holds, and reports how many rows it wrote.
func (s *Store) ApplySection(ctx context.Context, section int64) (int64, error) {
	return s.exec(ctx, fmt.Sprintf(applySQL, "", ""), section)
}

// ApplyRow does the same for one row of the section, by its
// metadata_items id: the item Plex has just refreshed, whose ratings the
// refresh erased. A row that is no movie or show, or that no stored item
// names, is left alone.
func (s *Store) ApplyRow(ctx context.Context, section, item int64) (int64, error) {
	// The stored items are narrowed to the ones naming the row's guid
	// before the contest, which the guids' index answers; the contest
	// itself is unchanged, since every item naming that guid is in it.
	return s.exec(ctx, fmt.Sprintf(applySQL,
		`WHERE x.guids && ARRAY[(SELECT split_part(r.guid, '`+editionMarker+`', 1) FROM metadata_items r WHERE r.id = $2::bigint)]`,
		`AND m.id = $2::bigint`), section, item)
}

func (s *Store) exec(ctx context.Context, sql string, args ...any) (int64, error) {
	if err := s.ready(ctx); err != nil {
		return 0, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return 0, fmt.Errorf("plexextras: apply to section %v: %w", args[0], err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("plexextras: apply to section %v: %w", args[0], err)
	}
	return tag.RowsAffected(), nil
}
