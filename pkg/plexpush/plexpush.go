// Package plexpush is the documents a pusher posts to cluster-plex's
// library routes, and their conversion into what the projection consumes
// (the 2026-12-02 pushed-library design). The pusher owns the files and
// decides the guids; nothing here knows who it is or reads anything of its
// own: a file's document is plexproject.Change spelled as JSON, its item
// chain already resolved.
package plexpush

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/mediactl/clusterplex/pkg/plexproject"
	"github.com/mediactl/clusterplex/pkg/plexseed"
)

// ErrInvalid is a document cluster-plex applies nothing of; the error says
// what is wrong with it.
var ErrInvalid = errors.New("plexpush: invalid")

var (
	// fileID is a file's id as the pusher names it: the cp:mediaFile stamp
	// of its rows. The projection finds a file's rows with LIKE, so an id
	// holds none of its wildcards, and no '#', which joins an id and a key.
	fileID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	// itemKey names another item a file is on: an episode's name.
	itemKey = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)
)

// ValidFileID reports whether id may name a file.
func ValidFileID(id string) bool { return fileID.MatchString(id) }

// The item types, as the documents spell them.
const (
	TypeMovie   = "movie"
	TypeShow    = "show"
	TypeSeason  = "season"
	TypeEpisode = "episode"
)

var types = map[string]plexproject.ItemType{
	TypeMovie: plexproject.TypeMovie, TypeShow: plexproject.TypeShow,
	TypeSeason: plexproject.TypeSeason, TypeEpisode: plexproject.TypeEpisode,
}

// File is one media file: where it is, what its tracks are, and the items
// it is on.
type File struct {
	// Version is the pusher's digest of the whole document, opaque here:
	// a row last applied at it, on the same chain, is current.
	Version string `json:"version"`
	// Path is the pusher's own path; cluster-plex maps it to Plex's.
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
	// ProbeHash names the probe: a row's streams are replaced only when it
	// moves.
	ProbeHash string `json:"probeHash,omitempty"`
	// MediaInfo is the file's container, video, audio and subtitle tracks;
	// Markers its skip segments; Sidecars the subtitle files beside it.
	MediaInfo *plexseed.Probe    `json:"mediaInfo,omitempty"`
	Markers   *plexseed.Markers  `json:"markers,omitempty"`
	Sidecars  []plexseed.Sidecar `json:"sidecars,omitempty"`
	// Items are the items the file is on: one, or one per episode a file
	// holding several is on, the first the item the file is filed under.
	Items []FileItem `json:"items"`
}

// FileItem is one item a file is on.
type FileItem struct {
	// Key is "" for the first item and names each other one (an episode's
	// name): the file's row on it is stamped <file id>#<key>.
	Key string `json:"key,omitempty"`
	// OriginalLanguage is the item's, BCP-47: the language of an audio
	// track the file does not tag.
	OriginalLanguage string `json:"originalLanguage,omitempty"`
	// Chain is the item's rows top down: the movie, or the show, the
	// season and the episode.
	Chain []Node `json:"chain"`
}

// Node is one row of a chain.
type Node struct {
	Type string `json:"type"`
	// ID is the pusher's own id for the item, stamped on the row a file
	// was applied for so the row is found again whatever guid Plex has
	// written on it since.
	ID string `json:"id"`
	// GUID is the guid the provider answers for the item; PriorGUID the
	// other form a row of it may still carry, "" for none.
	GUID      string `json:"guid"`
	PriorGUID string `json:"priorGuid,omitempty"`
	// Edition is a movie's edition, which Plex keeps as an item of its own
	// under the movie's guid.
	Edition string `json:"edition,omitempty"`
	Title   string `json:"title"`
	Year    int32  `json:"year,omitempty"`
	// Index is a season's or an episode's number.
	Index   int32     `json:"index,omitempty"`
	AddedAt time.Time `json:"addedAt,omitzero"`
	// Labels are the movie's or the show's Plex Labels; only a chain's
	// first node carries them.
	Labels []string `json:"labels,omitempty"`
}

// UIDs are the stamps of the rows a file with id has for the keys of the
// items it is on beside the first.
func UIDs(id string, keys []string) []string {
	out := []string{id}
	for _, k := range keys {
		if k != "" {
			out = append(out, plexproject.CoveredUID(id, k))
		}
	}
	return out
}

// Keys are the keys of the items f is on beside the first.
func (f File) Keys() []string {
	var out []string
	for _, it := range f.Items {
		if it.Key != "" {
			out = append(out, it.Key)
		}
	}
	return out
}

// Changes is f as the projection applies it, one Change per item it is on,
// for the file id at mapped, its path as Plex sees it.
func (f File) Changes(id, mapped string) ([]plexproject.Change, error) {
	switch {
	case !ValidFileID(id):
		return nil, fmt.Errorf("%w: %q is not a file id (letters, digits and -, at most 64)", ErrInvalid, id)
	case f.Version == "":
		return nil, fmt.Errorf("%w: the document has no version", ErrInvalid)
	case f.Path == "":
		return nil, fmt.Errorf("%w: the document has no path", ErrInvalid)
	case len(f.Items) == 0:
		return nil, fmt.Errorf("%w: the file is on no item", ErrInvalid)
	}
	in := plexseed.Input{
		Path: mapped, SizeBytes: f.SizeBytes, ProbeHash: f.ProbeHash,
		Probe: f.MediaInfo, Markers: f.Markers, Sidecars: f.Sidecars,
	}
	seen := map[string]bool{}
	out := make([]plexproject.Change, 0, len(f.Items))
	for i, it := range f.Items {
		switch {
		case i == 0 && it.Key != "":
			return nil, fmt.Errorf("%w: the first item carries a key (%q); only the others do", ErrInvalid, it.Key)
		case i > 0 && !itemKey.MatchString(it.Key):
			return nil, fmt.Errorf("%w: item %d has no usable key (%q)", ErrInvalid, i, it.Key)
		case seen[it.Key]:
			return nil, fmt.Errorf("%w: two items carry the key %q", ErrInvalid, it.Key)
		}
		seen[it.Key] = true
		chain, err := chainOf(it.Chain)
		if err != nil {
			return nil, fmt.Errorf("%w: item %d: %v", ErrInvalid, i, err)
		}
		uid := id
		if it.Key != "" {
			uid = plexproject.CoveredUID(id, it.Key)
		}
		c := plexproject.Change{
			UID: uid, PlexPath: mapped, SeedKey: f.Version,
			Item:  plexproject.Item{Chain: chain, OriginalLanguage: it.OriginalLanguage},
			Input: in,
		}
		c.Input.OriginalLanguage = it.OriginalLanguage
		out = append(out, c)
	}
	return out, nil
}

// chainOf is a document's chain as the projection's: a movie, or a show,
// its season and an episode.
func chainOf(nodes []Node) ([]plexproject.Node, error) {
	shape := make([]string, 0, len(nodes))
	for _, n := range nodes {
		shape = append(shape, n.Type)
	}
	switch strings.Join(shape, ">") {
	case TypeMovie, TypeShow + ">" + TypeSeason + ">" + TypeEpisode:
	default:
		return nil, fmt.Errorf("its chain is %q; a chain is a movie, or a show, a season and an episode", strings.Join(shape, ">"))
	}
	out := make([]plexproject.Node, 0, len(nodes))
	for i, n := range nodes {
		switch {
		case n.ID == "":
			return nil, fmt.Errorf("its %s has no id", n.Type)
		case !isGUID(n.GUID):
			return nil, fmt.Errorf("its %s's guid %q is not a guid (scheme://id)", n.Type, n.GUID)
		case n.PriorGUID != "" && !isGUID(n.PriorGUID):
			return nil, fmt.Errorf("its %s's priorGuid %q is not a guid (scheme://id)", n.Type, n.PriorGUID)
		case n.Title == "":
			return nil, fmt.Errorf("its %s has no title", n.Type)
		case n.Edition != "" && n.Type != TypeMovie:
			return nil, fmt.Errorf("its %s carries an edition; only a movie has one", n.Type)
		case len(n.Labels) > 0 && i > 0:
			return nil, fmt.Errorf("its %s carries labels; only the movie or the show does", n.Type)
		}
		p := plexproject.Node{
			Type: types[n.Type], UID: n.ID,
			// PMS keeps an edition as an item of its own under the movie's
			// guid, which is cluster-plex's to know.
			GUID: plexproject.EditionGUID(n.GUID, n.Edition), PriorGUID: plexproject.EditionGUID(n.PriorGUID, n.Edition),
			Edition: n.Edition, Title: n.Title, Index: n.Index, Year: n.Year, AddedAt: n.AddedAt, Labels: n.Labels,
		}
		// A movie and a show sort as Plex sorts a title; a season and an
		// episode by their own, as the projection has always written them.
		if i == 0 {
			p.TitleSort = plexproject.TitleSort(n.Title)
		} else {
			p.TitleSort = strings.ToLower(n.Title)
		}
		out = append(out, p)
	}
	return out, nil
}

func isGUID(g string) bool {
	i := strings.Index(g, "://")
	return i > 0 && i+3 < len(g) && !strings.Contains(g, "/edition/")
}

// Items is what Plex holds of items apart from their files.
type Items struct {
	Items []Item `json:"items"`
}

// Item is one movie, show, season or episode.
type Item struct {
	Type string `json:"type"`
	// GUIDs are the guids a Plex row of the item may carry, the one the
	// provider answers first.
	GUIDs []string `json:"guids"`
	// Rating and AudienceRating are a movie's or a show's two sortable
	// ratings, points out of ten. With neither the ratings are not told and
	// stay as they are; with either, both are written, the absent one and
	// null or 0 as none.
	Rating         *float64 `json:"rating,omitempty"`
	AudienceRating *float64 `json:"audienceRating,omitempty"`
	// Refresh says that what the provider answers for the item changed:
	// Plex is asked to refresh it.
	Refresh bool `json:"refresh,omitempty"`
}

// Validate refuses items the routes cannot act on.
func (d Items) Validate() error {
	for i, it := range d.Items {
		if _, ok := types[it.Type]; !ok {
			return fmt.Errorf("%w: item %d: type %q is not movie, show, season or episode", ErrInvalid, i, it.Type)
		}
		if len(it.GUIDs) == 0 || len(it.GUIDs) > 8 {
			return fmt.Errorf("%w: item %d names %d guids; 1 to 8 are allowed", ErrInvalid, i, len(it.GUIDs))
		}
		for _, g := range it.GUIDs {
			if !isGUID(g) {
				return fmt.Errorf("%w: item %d: %q is not a guid (scheme://id)", ErrInvalid, i, g)
			}
		}
		rated := it.Rating != nil || it.AudienceRating != nil
		if rated && it.Type != TypeMovie && it.Type != TypeShow {
			return fmt.Errorf("%w: item %d: a %s has no sortable ratings", ErrInvalid, i, it.Type)
		}
		for _, r := range []*float64{it.Rating, it.AudienceRating} {
			if r != nil && (*r < 0 || *r > 10 || *r != *r) {
				return fmt.Errorf("%w: item %d: a rating of %v is not between 0 and 10", ErrInvalid, i, *r)
			}
		}
	}
	return nil
}

// Rated reports whether it tells its ratings, and what they are.
func (it Item) Rated() (plexproject.Rating, bool) {
	if it.Rating == nil && it.AudienceRating == nil {
		return plexproject.Rating{}, false
	}
	tenths := func(p *float64) int64 {
		if p == nil {
			return 0
		}
		return int64(*p*10 + 0.5)
	}
	return plexproject.Rating{Critic: tenths(it.Rating), Audience: tenths(it.AudienceRating)}, true
}

// Sync is the pusher's whole library without its documents.
type Sync struct {
	Files []SyncFile `json:"files"`
}

// SyncFile is one file the pusher holds.
type SyncFile struct {
	ID string `json:"id"`
	// Version is the version of the document the pusher would post; "" for
	// a file it cannot describe yet, whose rows are kept and never asked
	// for.
	Version string `json:"version"`
	// Keys are the keys of the items the file is on beside the first.
	Keys []string `json:"keys,omitempty"`
}

// Validate refuses a sync whose ids the projection could not look for.
func (s Sync) Validate() error {
	seen := make(map[string]bool, len(s.Files))
	for i, f := range s.Files {
		switch {
		case !ValidFileID(f.ID):
			return fmt.Errorf("%w: file %d: %q is not a file id", ErrInvalid, i, f.ID)
		case seen[f.ID]:
			return fmt.Errorf("%w: file %q is listed twice", ErrInvalid, f.ID)
		}
		seen[f.ID] = true
		for _, k := range f.Keys {
			if !itemKey.MatchString(k) {
				return fmt.Errorf("%w: file %q: %q is not an item key", ErrInvalid, f.ID, k)
			}
		}
	}
	return nil
}
