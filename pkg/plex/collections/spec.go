// Package collections reconciles clustarr's PlexCollection resources
// (catalog.clustarr.io/v1alpha1; clustarr's
// docs/superpowers/specs/2026-11-10-plex-collections-design.md) into
// Plex's own collections: a smart one's filter compiled as Plex Web
// encodes it, a normal one's members, and each one's presentation.
package collections

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// Spec mirrors PlexCollection's spec (clustarr's
// api/catalog/v1alpha1/plexcollection_types.go), read from the resource
// through the dynamic client; field names and JSON keys are the same.
type Spec struct {
	Library  string   `json:"library"`
	Title    string   `json:"title"`
	ItemType string   `json:"itemType"`
	Filter   *Filter  `json:"filter,omitempty"`
	Sort     *Sort    `json:"sort,omitempty"`
	Limit    *int32   `json:"limit,omitempty"`
	Members  *Members `json:"members,omitempty"`
	// TMDBCollection makes the collection a TMDB collection's: a normal
	// collection in Plex whose members and unstated presentation clustarr
	// answers (Catalog).
	TMDBCollection *TMDBCollection `json:"tmdbCollection,omitempty"`
	Summary        *string         `json:"summary,omitempty"`
	SortTitle      *string         `json:"sortTitle,omitempty"`
	// ContentRating is the collection's own content rating in Plex. An
	// account whose share lists the ratings it may play is shown only the
	// collections whose own rating is one of them, whatever their items
	// are rated, and Plex gives a collection none.
	ContentRating *string     `json:"contentRating,omitempty"`
	Poster        *Image      `json:"poster,omitempty"`
	Background    *Image      `json:"background,omitempty"`
	Settings      *Settings   `json:"settings,omitempty"`
	Visibility    *Visibility `json:"visibility,omitempty"`
	// Labels are the Plex labels the collection carries.
	Labels []string `json:"labels,omitempty"`
	// Topics say what the collection is about: each is a label
	// Clustarr-topic-<slug> on the collection (TopicLabel), which an
	// account avoiding the topic is shown none of.
	Topics []string `json:"topics,omitempty"`
	// Recommended is the part of spec.recommended cluster-plex reads.
	Recommended *Recommended `json:"recommended,omitempty"`
}

// Smart keeps listed members in Plex as a smart collection of them: its
// filter names exactly their items' GUIDs, so two collections of one title
// stay apart (a normal collection is its title). Unwatched adds "not
// watched" for whoever looks.
type Smart struct {
	Unwatched bool `json:"unwatched,omitempty"`
}

// Recommended is the part of spec.recommended cluster-plex reads: a
// declaration for everyone is never a collection in Plex, and Smart asks
// for the collection to be a smart one of its members.
type Recommended struct {
	Everyone bool   `json:"everyone,omitempty"`
	Smart    *Smart `json:"smart,omitempty"`
}

// SmartMembers is the form rule: members.smart if set, else
// recommended.smart of a recommended spec, else nil. Non-nil means the
// collection is a smart collection of its members' GUIDs. A recommended
// spec's members are written in another apply than its form, so the form
// is read from either, and a collection is never a normal one in between.
func (s Spec) SmartMembers() *Smart {
	if s.Members != nil && s.Members.Smart != nil {
		return s.Members.Smart
	}
	if s.Recommended != nil {
		return s.Recommended.Smart
	}
	return nil
}

// smartOfMembers says the collection is kept as a smart collection of its
// members: a filter or a TMDB collection is its own form and wins.
func (s Spec) smartOfMembers() bool {
	return s.Filter == nil && s.TMDBCollection == nil && s.SmartMembers() != nil
}

// Filter is a smart collection's filter: the top level's match (all or
// any) and its rules.
type Filter struct {
	Match string `json:"match,omitempty"`
	Rules []Rule `json:"rules"`
}

// Rule is a condition (Field, Operator, Value) or a group (Match, Rules).
type Rule struct {
	Field    string      `json:"field,omitempty"`
	Operator string      `json:"operator,omitempty"`
	Value    string      `json:"value,omitempty"`
	Match    string      `json:"match,omitempty"`
	Rules    []Condition `json:"rules,omitempty"`
}

// Condition is one field compared with a value.
type Condition struct {
	Field    string `json:"field"`
	Operator string `json:"operator"`
	Value    string `json:"value,omitempty"`
}

// Sort is a smart collection's sort: Plex's sort key and its direction.
type Sort struct {
	Field      string `json:"field"`
	Descending bool   `json:"descending,omitempty"`
}

// Members are a normal collection's items, or a smart one's.
type Members struct {
	Items []Member `json:"items"`
	// Smart keeps the members in Plex as a smart collection of them.
	Smart *Smart `json:"smart,omitempty"`
}

// Member is a clustarr Movie or Series by name, in the resource's
// namespace.
type Member struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// TMDBCollection names a TMDB collection by its id.
type TMDBCollection struct {
	ID int64 `json:"id"`
}

// Image is a poster's or background's source URL.
type Image struct {
	URL string `json:"url"`
}

// Settings are the collection's mode and a normal collection's order, in
// words (default, hideCollection, hideItems, showCollectionAndItems;
// releaseDate, alphabetical).
type Settings struct {
	Mode  string `json:"mode,omitempty"`
	Order string `json:"order,omitempty"`
}

// Visibility is where Plex promotes the collection's hub.
type Visibility struct {
	LibraryRecommended bool `json:"libraryRecommended"`
	Home               bool `json:"home"`
	FriendsHome        bool `json:"friendsHome"`
}

// SpecOf reads a PlexCollection's spec.
func SpecOf(u *unstructured.Unstructured) (Spec, error) {
	raw, ok := u.Object["spec"].(map[string]any)
	if !ok {
		return Spec{}, fmt.Errorf("PlexCollection %s/%s: no spec", u.GetNamespace(), u.GetName())
	}
	var s Spec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &s); err != nil {
		return Spec{}, fmt.Errorf("PlexCollection %s/%s: spec: %w", u.GetNamespace(), u.GetName(), err)
	}
	return s, nil
}

// memberItems are the members the spec lists.
func (s Spec) memberItems() []Member {
	if s.Members == nil {
		return nil
	}
	return s.Members.Items
}
