package collections

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mediactl/clusterplex/pkg/plex/api"
)

// The Synced condition's reasons (the design's Status). Synced, Created,
// Adopted and MembersPending read True; the rest False.
const (
	ReasonSynced           = "Synced"
	ReasonCreated          = "Created"
	ReasonAdopted          = "Adopted"
	ReasonMembersPending   = "MembersPending"
	ReasonWaiting          = "Waiting"
	ReasonInvalidRule      = "InvalidRule"
	ReasonUnknownValue     = "UnknownValue"
	ReasonLibraryNotFound  = "LibraryNotFound"
	ReasonNotSmart         = "NotSmart"
	ReasonNotAdoptable     = "NotAdoptable"
	ReasonConflict         = "Conflict"
	ReasonImageUnavailable = "ImageUnavailable"
	ReasonPlexUnavailable  = "PlexUnavailable"
	// ReasonCatalogUnavailable: clustarr's provider, which answers a TMDB
	// collection, could not be asked.
	ReasonCatalogUnavailable = "CatalogUnavailable"
)

// Healthy says whether a reason reads Synced=True.
func Healthy(reason string) bool {
	switch reason {
	case ReasonSynced, ReasonCreated, ReasonAdopted, ReasonMembersPending:
		return true
	}
	return false
}

// PMS is the Plex Media Server API a Syncer uses; *api.Client is one.
type PMS interface {
	Sections(ctx context.Context) ([]api.Section, error)
	Collections(ctx context.Context, sectionKey string) ([]api.Collection, error)
	Collection(ctx context.Context, ratingKey string) (api.Collection, error)
	CreateCollection(ctx context.Context, sectionKey string, itemType int, title, uri string, smart bool) (api.Collection, error)
	SetCollectionFilter(ctx context.Context, ratingKey, uri string) error
	AddCollectionItems(ctx context.Context, ratingKey, uri string) error
	RemoveCollectionItem(ctx context.Context, ratingKey, itemRatingKey string) error
	CollectionChildren(ctx context.Context, ratingKey string) ([]api.Item, error)
	SectionItems(ctx context.Context, sectionKey string, itemType int) ([]api.Item, error)
	EditCollection(ctx context.Context, sectionKey, ratingKey, field, value string) error
	CollectionPrefs(ctx context.Context, ratingKey string) (api.CollectionPrefs, error)
	SetCollectionPrefs(ctx context.Context, ratingKey string, mode, order *int) error
	Posters(ctx context.Context, ratingKey, kind string) ([]api.Poster, error)
	UploadImage(ctx context.Context, ratingKey, kind string, body []byte, contentType string) error
	ManagedHubs(ctx context.Context, sectionKey string) ([]api.ManagedHub, error)
	CreateManagedHub(ctx context.Context, sectionKey, ratingKey string, v api.ManagedHub) error
	UpdateManagedHub(ctx context.Context, sectionKey string, v api.ManagedHub) error
	DeleteCollection(ctx context.Context, ratingKey string) error
	SectionMeta(ctx context.Context, sectionKey string) (api.SectionMeta, error)
	TagValues(ctx context.Context, path string) ([]api.TagValue, error)
}

var _ PMS = (*api.Client)(nil)

// MemberResolver gives the Plex GUID each member's clustarr Movie or
// Series carries; a member it cannot find is absent from the map.
type MemberResolver interface {
	GUIDs(ctx context.Context, namespace string, members []Member) (map[Member]string, error)
}

// ImageFetcher reads an image from its URL.
type ImageFetcher func(ctx context.Context, url string) (body []byte, contentType string, err error)

// ImageState is an image the resource's status records as uploaded.
type ImageState struct {
	URL, SHA1 string
	FetchedAt time.Time
}

// Previous is what the resource's status recorded at the last sync.
type Previous struct {
	RatingKey  string
	Adopted    bool
	Poster     *ImageState
	Background *ImageState
	// HeldByOthers are the collections other resources hold, ratingKey to
	// the holder's name: never adopted, so two resources never write one
	// collection.
	HeldByOthers map[string]string
	// HubLayout says a PlexHubLayout lists the collection: where its hub
	// is promoted is the layout's, and spec.visibility is not applied.
	HubLayout bool
	// Labels are the labels the last sync put on the collection: the
	// spec's then. One the spec no longer lists is taken off.
	Labels []string
	// ContentRating is the content rating the last sync kept on the
	// collection: the spec's then. With none stated any more it is taken
	// off, if Plex still holds that one.
	ContentRating string
}

// Outcome is a sync's result, which the resource's status records.
type Outcome struct {
	RatingKey string
	Adopted   bool
	// Content is a smart collection's filter as a person reads it,
	// "library/sections/<n>/all?<decoded query>".
	Content                   string
	ItemCount, MissingMembers int
	Missing                   []Member
	Poster, Background        *ImageState
	Reason, Message           string
	// Action is what this sync did to Plex's collection: ActionCreated,
	// ActionAdopted, or "".
	Action string
	// PutBack names what Plex held differently and the sync put back.
	PutBack []string
	// Labels are the labels the spec lists, which the status records as
	// the ones this controller keeps on the collection. A sync that did not
	// reach Plex keeps the last sync's.
	Labels []string
	// ContentRating is the content rating the spec states, recorded the
	// same way.
	ContentRating string
	// Withdrawn says a smart collection of members had no member in Plex
	// and holds no collection now: the status keeps nothing of the one it
	// had (its key, content and count), where a refusal keeps the last
	// sync's.
	Withdrawn bool
}

// Labeler is the part of Plex's API that edits a collection's labels. The
// client implements it; a PMS that does not leaves labels alone.
type Labeler interface {
	EditCollectionLabels(ctx context.Context, sectionKey, ratingKey string, add, remove []string) error
}

// Outcome.Action's values.
const (
	ActionCreated = "Created"
	ActionAdopted = "Adopted"
)

// Syncer brings Plex's collections in line with PlexCollection specs.
// Each section's Meta, tag lists and GUID index are cached until Forget.
type Syncer struct {
	PMS       PMS
	MachineID string
	Members   MemberResolver
	// Catalog answers a TMDB collection's members and presentation.
	Catalog Catalog
	Fetch   ImageFetcher
	Now     func() time.Time
	// Sections finds the library a title names; nil is by exact title.
	Sections SectionFinder

	mu    sync.Mutex
	metas map[string]api.SectionMeta
	tags  map[string]map[string]string // tag path -> lower-case title -> id
	guids map[string]guidIndex         // "section/type" -> base GUID -> rating keys
}

// Forget drops the cached Meta, tag lists and GUID indexes: on Plex's
// start, and whenever the caller wants them read afresh.
func (s *Syncer) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metas, s.tags, s.guids = nil, nil, nil
}

// refusal is a sync stopped for a reason before Plex was changed.
type refusal struct{ reason, message string }

func (r refusal) Error() string { return r.message }

func refuse(reason, format string, a ...any) error {
	return refusal{reason, fmt.Sprintf(format, a...)}
}

// reasonOf is an error's condition reason: a refusal's own, a compile
// error's, else Plex being unavailable.
func reasonOf(err error) string {
	var r refusal
	switch {
	case errors.As(err, &r):
		return r.reason
	case errors.Is(err, ErrInvalidRule):
		return ReasonInvalidRule
	case errors.Is(err, ErrUnknownValue):
		return ReasonUnknownValue
	}
	return ReasonPlexUnavailable
}

// Sync brings Plex's collection in line with spec: the design's steps.
// It never creates or changes anything before every rule of the filter
// compiles, and never creates when Plex could not say what it holds.
func (s *Syncer) Sync(ctx context.Context, namespace string, spec Spec, prev Previous) Outcome {
	out := Outcome{
		RatingKey: prev.RatingKey, Adopted: prev.Adopted, Poster: prev.Poster, Background: prev.Background,
		Labels: prev.Labels, ContentRating: prev.ContentRating,
	}
	if err := s.sync(ctx, namespace, spec, prev, &out); err != nil {
		out.Reason, out.Message = reasonOf(err), err.Error()
	}
	return out
}

func (s *Syncer) sync(ctx context.Context, namespace string, spec Spec, prev Previous, out *Outcome) error {
	// 1. The library.
	section, err := s.section(ctx, spec)
	if err != nil {
		return err
	}
	smartMembers := spec.smartOfMembers()
	smart := spec.Filter != nil || smartMembers
	if spec.Recommended != nil && spec.Recommended.Everyone {
		// A declaration for everyone is read by the people's collections
		// and is never a collection in Plex.
		return refuse(ReasonWaiting, "a declaration for everyone is never a collection in Plex; each person's own is")
	}

	// 2. Compile a smart collection's filter -- every rule checked and
	// every tag resolved before Plex is touched -- or resolve a normal
	// one's members to Plex items. A TMDB collection is a normal one
	// whose members, and whatever the spec leaves out of its title,
	// summary, poster and background, clustarr answers.
	var meta api.SectionMeta
	var members memberPlan
	switch {
	case spec.TMDBCollection != nil:
		var items []CatalogItem
		if spec, items, err = s.fromCatalog(ctx, spec); err != nil {
			return err
		}
		if members, err = s.planCatalogItems(ctx, section.Key, spec, items); err != nil {
			return err
		}
		out.MissingMembers = len(members.missing)
		out.Missing = members.missing[:min(len(members.missing), maxMissing)]
	case smartMembers:
		// The members as Plex holds them, before anything is written: a
		// filter naming none would match the whole library.
		if spec.Members != nil && len(spec.Members.Items) > 0 {
			if members, err = s.planMembers(ctx, namespace, section.Key, spec); err != nil {
				return err
			}
		}
		out.MissingMembers = len(members.missing)
		out.Missing = members.missing[:min(len(members.missing), maxMissing)]
		if len(members.guids) == 0 {
			return s.withdraw(ctx, prev, out, len(spec.memberItems()))
		}
		if meta, err = s.meta(ctx, section.Key); err != nil {
			return err
		}
		if _, err := s.compileMembers(spec, members, meta, Carry{}); err != nil {
			return err
		}
	case smart:
		if meta, err = s.meta(ctx, section.Key); err != nil {
			return err
		}
		if _, err := s.compile(ctx, spec, meta, Carry{}); err != nil {
			return err
		}
	default:
		if members, err = s.planMembers(ctx, namespace, section.Key, spec); err != nil {
			return err
		}
		out.MissingMembers = len(members.missing)
		out.Missing = members.missing[:min(len(members.missing), maxMissing)]
	}

	// 3. Find, adopt or create.
	var col *api.Collection
	var adopted bool
	var reformNote string
	// reform deletes the recorded collection, which is of the other form,
	// and forgets what went with it: the resource goes on as if it held
	// none, so every rule of its form still decides.
	reform := func(rk, note string) error {
		if err := s.PMS.DeleteCollection(ctx, rk); err != nil && !errors.Is(err, api.ErrNotFound) {
			return err
		}
		prev.RatingKey, prev.Poster, prev.Background, prev.Labels, prev.ContentRating, prev.Adopted = "", nil, nil, nil, "", false
		out.RatingKey, out.Adopted, out.Poster, out.Background, out.Labels, out.ContentRating = "", false, nil, nil, nil, ""
		reformNote = fmt.Sprintf("; deleted its %s collection (ratingKey %s), which the form is not", note, rk)
		return nil
	}
	switch {
	case smartMembers:
		var reformed string
		if col, adopted, reformed, err = s.findMembers(ctx, section.Key, spec, prev.RatingKey, prev.HeldByOthers); err != nil {
			return err
		}
		if reformed != "" {
			// The recorded collection is a normal one and the resource a
			// smart one of its members now.
			if err := reform(reformed, "normal"); err != nil {
				return err
			}
		}
	case spec.Filter == nil && spec.TMDBCollection == nil && prev.RatingKey != "" && prev.HeldByOthers[prev.RatingKey] == "":
		// A normal collection of members whose recorded collection is a
		// smart one of members: the way back from a shared title. Only its
		// own recorded one is deleted, never a same-title one it did not
		// make; a title another normal resource holds is that resource's
		// (firstHolder), and nothing is made under it.
		//
		// This read of the recorded collection is the sync's one: find is
		// given no ratingKey here, and would read it again. (It was, for
		// every normal collection of members at every sync.)
		c, err := s.PMS.Collection(ctx, prev.RatingKey)
		switch {
		case err != nil && !errors.Is(err, api.ErrNotFound):
			return err
		case err == nil && c.Subtype == spec.ItemType && c.Smart:
			// Every normal rule decides as if none were recorded, and the
			// recorded one is deleted only when they let a collection be
			// made or adopted: a refusal leaves it as it is. It is no
			// other collection's rival for the title, and a smart collection
			// another resource holds is its own filter, not a holder of the
			// title.
			if col, adopted, err = s.find(ctx, section.Key, spec, "", prev.HeldByOthers, prev.RatingKey); err != nil {
				return err
			}
			if err := reform(prev.RatingKey, "smart"); err != nil {
				return err
			}
		case err == nil && c.Subtype == spec.ItemType:
			// The recorded collection, a normal one: the resource's, as
			// find answers it.
			col = &c
		default:
			// Deleted in Plex, or the key names something else now: one of
			// the title, as find looks for it past a recorded key.
			if col, adopted, err = s.find(ctx, section.Key, spec, "", prev.HeldByOthers, ""); err != nil {
				return err
			}
		}
	default:
		if col, adopted, err = s.find(ctx, section.Key, spec, prev.RatingKey, prev.HeldByOthers, ""); err != nil {
			return err
		}
	}
	var notes []string
	wrote := false
	switch {
	case col == nil:
		uri, err := s.contentURI(ctx, section.Key, spec, meta, members)
		if err != nil {
			return err
		}
		c, err := s.PMS.CreateCollection(ctx, section.Key, ItemTypeNumber(spec.ItemType), spec.Title, uri, smart)
		if err != nil {
			return err
		}
		col, out.Adopted, out.Reason, out.Action = &c, false, ReasonCreated, ActionCreated
		out.Message = fmt.Sprintf("created in Plex (ratingKey %s)", c.RatingKey)
	case adopted:
		out.Adopted, out.Reason, out.Action = true, ReasonAdopted, ActionAdopted
		out.Message = fmt.Sprintf("adopted Plex's collection %q (ratingKey %s)", col.Title, col.RatingKey)
	default:
		out.Reason = ReasonSynced
	}
	out.Message += reformNote
	out.RatingKey = col.RatingKey
	created := out.Reason == ReasonCreated

	// 4. The content: the resource wins. A smart collection's sort or
	// limit the spec leaves out is Plex's, carried.
	if !created && !smart {
		changed, err := s.syncMembers(ctx, col.RatingKey, members)
		if err != nil {
			return err
		}
		if changed {
			notes, wrote = append(notes, "members"), true
		}
	}
	if !created && smart {
		current, carry := ParseContent(col.Content)
		var q string
		if smartMembers {
			q, err = s.compileMembers(spec, members, meta, carry)
		} else {
			q, err = s.compile(ctx, spec, meta, carry)
		}
		if err != nil {
			return err
		}
		if q != current && (!smartMembers || !sameMembersQuery(q, current)) {
			if err := s.PMS.SetCollectionFilter(ctx, col.RatingKey, SmartURI(s.MachineID, section.Key, q)); err != nil {
				return err
			}
			notes, wrote = append(notes, "filter"), true
		}
	}

	// 5. Title, summary and sort title, each only when stated.
	for _, f := range []struct {
		field string
		want  *string
		have  string
	}{{"title", &spec.Title, col.Title}, {"summary", spec.Summary, col.Summary}, {"titleSort", spec.SortTitle, col.TitleSort}} {
		if f.want == nil || *f.want == f.have {
			continue
		}
		if err := s.PMS.EditCollection(ctx, section.Key, col.RatingKey, f.field, *f.want); err != nil {
			return err
		}
		wrote = true
		if !created {
			notes = append(notes, f.field)
		}
	}

	// 5b. Labels: the spec's are put on, and one this controller put on
	// that the spec no longer lists is taken off.
	// A topic is a label too (TopicLabel).
	labels := wantedLabels(spec)
	if l, ok := s.PMS.(Labeler); ok && (len(labels) > 0 || len(prev.Labels) > 0) {
		changed, err := s.syncLabels(ctx, l, section.Key, col.RatingKey, labels, prev.Labels)
		if err != nil {
			return err
		}
		out.Labels = slices.Clone(labels)
		if changed {
			wrote = true
			if !created {
				notes = append(notes, "labels")
			}
		}
	}

	// 5c. The content rating: the spec's is put on and locked, and one
	// this controller put on is taken off when the spec states none any
	// more. One Plex holds that this controller did not put there is left:
	// somebody set it in Plex.
	switch {
	case spec.ContentRating != nil && *spec.ContentRating != "":
		if col.ContentRating != *spec.ContentRating {
			if err := s.PMS.EditCollection(ctx, section.Key, col.RatingKey, "contentRating", *spec.ContentRating); err != nil {
				return err
			}
			wrote = true
			if !created {
				notes = append(notes, "contentRating")
			}
		}
		out.ContentRating = *spec.ContentRating
	case prev.ContentRating != "":
		if col.ContentRating == prev.ContentRating {
			if err := s.PMS.EditCollection(ctx, section.Key, col.RatingKey, "contentRating", ""); err != nil {
				return err
			}
			wrote = true
			notes = append(notes, "contentRating")
		}
		out.ContentRating = ""
	}

	// 6. Presentation, each part only when stated. An image that cannot
	// be set is reported, and holds back nothing else.
	shown, err := s.present(ctx, section.Key, col, spec, prev, out)
	if err != nil {
		return err
	}
	if len(shown.changed) > 0 && !created {
		notes = append(notes, shown.changed...)
	}

	// 7. What Plex holds now.
	if wrote {
		if c, err := s.PMS.Collection(ctx, col.RatingKey); err == nil {
			col = &c
		}
	}
	out.ItemCount = col.ChildCount
	if q, _ := ParseContent(col.Content); q != "" {
		out.Content = "library/sections/" + section.Key + "/all?" + Decode(q)
	}
	out.PutBack = notes
	if len(notes) > 0 {
		drift := "put back what Plex held differently: " + strings.Join(notes, ", ")
		if out.Message != "" {
			out.Message += "; " + drift
		} else {
			out.Message = drift
		}
	}
	if out.Message == "" {
		out.Message = "Plex matches the resource"
	}
	if out.MissingMembers > 0 {
		out.Reason = ReasonMembersPending
		out.Message = fmt.Sprintf("%d of %d members are not in Plex yet (not scanned or matched, or not in clustarr); %s", out.MissingMembers, members.total, out.Message)
	}
	if len(shown.problems) > 0 {
		out.Reason = ReasonImageUnavailable
		out.Message = fmt.Sprintf("could not set the %s; %s", strings.Join(shown.problems, "; the "), out.Message)
	}
	return nil
}

// syncLabels puts want on the collection and takes off the labels of
// before that want no longer lists, comparing without regard to case as
// Plex does; it says whether it changed anything.
func (s *Syncer) syncLabels(ctx context.Context, l Labeler, sectionKey, ratingKey string, want, before []string) (bool, error) {
	col, err := s.PMS.Collection(ctx, ratingKey)
	if err != nil {
		return false, err
	}
	has := func(list []string, v string) bool {
		return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, v) })
	}
	var held []string
	for _, t := range col.Labels {
		held = append(held, t.Tag)
	}
	var add, remove []string
	for _, w := range want {
		if !has(held, w) && !has(add, w) {
			add = append(add, w)
		}
	}
	for _, b := range before {
		if !has(want, b) && has(held, b) && !has(remove, b) {
			remove = append(remove, b)
		}
	}
	if len(add)+len(remove) == 0 {
		return false, nil
	}
	if err := l.EditCollectionLabels(ctx, sectionKey, ratingKey, add, remove); err != nil {
		return false, err
	}
	return true, nil
}

// fromCatalog is a TMDB collection's spec with what it leaves out filled
// in from clustarr -- the title, summary, poster and background -- and
// the collection's movies. A catalog that cannot be asked, or that holds
// no movie of the collection, is a refusal: Plex is left as it is.
func (s *Syncer) fromCatalog(ctx context.Context, spec Spec) (Spec, []CatalogItem, error) {
	id := spec.TMDBCollection.ID
	if spec.ItemType != "movie" {
		return spec, nil, refuse(ReasonInvalidRule, "a TMDB collection holds movies, not %ss", spec.ItemType)
	}
	if s.Catalog == nil {
		return spec, nil, refuse(ReasonCatalogUnavailable, "no clustarr metadata provider to ask for TMDB collection %d", id)
	}
	col, err := s.Catalog.TMDBCollection(ctx, id)
	switch {
	case errors.Is(err, ErrNoSuchCollection):
		return spec, nil, refuse(ReasonWaiting, "clustarr holds no movie of TMDB collection %d yet; the collection is made once it does", id)
	case err != nil:
		return spec, nil, refuse(ReasonCatalogUnavailable, "asking clustarr for TMDB collection %d: %v", id, err)
	}
	if spec.Title == "" {
		spec.Title = col.Title
	}
	if spec.Title == "" {
		return spec, nil, refuse(ReasonWaiting, "TMDB collection %d has no title in clustarr yet, and the resource states none", id)
	}
	if spec.Summary == nil && col.Summary != "" {
		spec.Summary = &col.Summary
	}
	if spec.Poster == nil && col.Poster != "" {
		spec.Poster = &Image{URL: col.Poster}
	}
	if spec.Background == nil && col.Background != "" {
		spec.Background = &Image{URL: col.Background}
	}
	return spec, col.Items, nil
}

// contentURI is what a new collection is created with: a smart one's
// compiled filter, or a normal one's items. A normal collection none of
// whose members Plex holds is not created.
func (s *Syncer) contentURI(ctx context.Context, sectionKey string, spec Spec, meta api.SectionMeta, members memberPlan) (string, error) {
	if spec.smartOfMembers() {
		q, err := s.compileMembers(spec, members, meta, Carry{})
		if err != nil {
			return "", err
		}
		return SmartURI(s.MachineID, sectionKey, q), nil
	}
	if spec.Filter != nil {
		q, err := s.compile(ctx, spec, meta, Carry{})
		if err != nil {
			return "", err
		}
		return SmartURI(s.MachineID, sectionKey, q), nil
	}
	if len(members.want) == 0 {
		return "", refuse(ReasonWaiting, "none of its %d members is in Plex yet; the collection is created once one is", members.total)
	}
	return ItemsURI(s.MachineID, members.want), nil
}

// section is the library the spec names, by title (or, through Sections,
// a title it had), holding its item type.
func (s *Syncer) section(ctx context.Context, spec Spec) (api.Section, error) {
	all, err := s.PMS.Sections(ctx)
	if err != nil {
		return api.Section{}, err
	}
	found := s.Sections.find(all, spec.Library)
	switch len(found) {
	case 0:
		return api.Section{}, refuse(ReasonLibraryNotFound, "Plex has no library titled %q", spec.Library)
	case 1:
	default:
		return api.Section{}, refuse(ReasonLibraryNotFound, "Plex has %d libraries titled %q", len(found), spec.Library)
	}
	want := "show"
	if spec.ItemType == "movie" {
		want = "movie"
	}
	if found[0].Type != want {
		return api.Section{}, refuse(ReasonInvalidRule, "library %q holds %ss, not %ss", spec.Library, found[0].Type, spec.ItemType)
	}
	return found[0], nil
}

// find is the collection the resource holds: its recorded ratingKey's,
// else one of its title (in any case) and item type to adopt, never one
// another resource holds; nil when there is none.
// ignore is a collection that is not looked at (the recorded one about to
// be deleted). Only a 404 for the recorded ratingKey lets it look further, and a
// candidate it may not adopt stops it, so nothing is ever created beside
// a collection Plex already has.
func (s *Syncer) find(ctx context.Context, sectionKey string, spec Spec, ratingKey string, held map[string]string, ignore string) (*api.Collection, bool, error) {
	smart := spec.Filter != nil
	if ratingKey != "" {
		c, err := s.PMS.Collection(ctx, ratingKey)
		switch {
		case err == nil && c.Subtype == spec.ItemType && c.Smart == smart:
			return &c, false, nil
		case err == nil, errors.Is(err, api.ErrNotFound):
			// Deleted in Plex, or the key names something else now.
		default:
			return nil, false, err
		}
	}
	list, err := s.PMS.Collections(ctx, sectionKey)
	if err != nil {
		return nil, false, err
	}
	var adoptable []api.Collection
	var notByPerson, otherKind, heldCol *api.Collection
	for i, c := range list {
		if !strings.EqualFold(c.Title, spec.Title) || c.Subtype != spec.ItemType {
			continue
		}
		switch {
		case c.RatingKey == ignore:
			// The collection about to be deleted: no rival.
		case held[c.RatingKey] != "" && ignore != "" && c.Smart:
			// After a way back from a smart collection: another's smart
			// one is its filter's, and shares the title.
		case held[c.RatingKey] != "":
			heldCol = &list[i]
		case !c.MadeByPerson():
			notByPerson = &list[i]
		case c.Smart != smart:
			otherKind = &list[i]
		default:
			adoptable = append(adoptable, c)
		}
	}
	switch {
	case len(adoptable) == 1:
		return &adoptable[0], true, nil
	case len(adoptable) > 1:
		return nil, false, refuse(ReasonConflict, "Plex has %d collections titled %q; delete or rename all but one", len(adoptable), spec.Title)
	case heldCol != nil:
		return nil, false, refuse(ReasonConflict, "Plex's collection %q (ratingKey %s) is held by the PlexCollection %q; it is not adopted, and this one is created once that resource's title is put back on it", heldCol.Title, heldCol.RatingKey, held[heldCol.RatingKey])
	case notByPerson != nil:
		return nil, false, refuse(ReasonNotAdoptable, "Plex's collection %q was made by a metadata agent (%s), not a person, and is never adopted; retitle the resource", spec.Title, notByPerson.GUID)
	case otherKind != nil:
		kinds := map[bool]string{true: "smart", false: "normal"}
		return nil, false, refuse(ReasonNotSmart, "Plex's collection %q is a %s collection and the resource a %s one", spec.Title, kinds[otherKind.Smart], kinds[smart])
	}
	return nil, false, nil
}

// meta is a section's Meta, cached.
func (s *Syncer) meta(ctx context.Context, sectionKey string) (api.SectionMeta, error) {
	s.mu.Lock()
	m, ok := s.metas[sectionKey]
	s.mu.Unlock()
	if ok {
		return m, nil
	}
	m, err := s.PMS.SectionMeta(ctx, sectionKey)
	if err != nil {
		return api.SectionMeta{}, err
	}
	s.mu.Lock()
	if s.metas == nil {
		s.metas = map[string]api.SectionMeta{}
	}
	s.metas[sectionKey] = m
	s.mu.Unlock()
	return m, nil
}

func (s *Syncer) compile(ctx context.Context, spec Spec, meta api.SectionMeta, carry Carry) (string, error) {
	resolve := func(field, name string) (string, error) {
		path := meta.TagPaths[field]
		if path == "" {
			return "", fmt.Errorf("%w: %s lists no values", ErrInvalidRule, field)
		}
		id, cached, err := s.tagID(ctx, path, name, false)
		if err == nil && id == "" && cached {
			// A tag newer than the cached list: read it once more.
			id, _, err = s.tagID(ctx, path, name, true)
		}
		return id, err
	}
	return Compile(*spec.Filter, spec.Sort, spec.Limit, spec.ItemType, meta, resolve, carry)
}

// tagID is a tag's id by name, case-insensitively, from the path's list:
// the cached one unless fresh, reporting whether the answer was cached.
func (s *Syncer) tagID(ctx context.Context, path, name string, fresh bool) (string, bool, error) {
	key := strings.ToLower(name)
	s.mu.Lock()
	ids, ok := s.tags[path]
	s.mu.Unlock()
	if ok && !fresh {
		return ids[key], true, nil
	}
	vals, err := s.PMS.TagValues(ctx, path)
	if err != nil {
		return "", false, err
	}
	ids = make(map[string]string, len(vals))
	for _, v := range vals {
		if _, dup := ids[strings.ToLower(v.Title)]; !dup {
			ids[strings.ToLower(v.Title)] = v.ID
		}
	}
	s.mu.Lock()
	if s.tags == nil {
		s.tags = map[string]map[string]string{}
	}
	s.tags[path] = ids
	s.mu.Unlock()
	return ids[key], false, nil
}

// Delete deletes the collection a resource recorded; without a recorded
// ratingKey it deletes nothing.
func (s *Syncer) Delete(ctx context.Context, ratingKey string) error {
	if ratingKey == "" {
		return nil
	}
	return s.PMS.DeleteCollection(ctx, ratingKey)
}

// compileMembers is the filter of a smart collection of members.
func (s *Syncer) compileMembers(spec Spec, members memberPlan, meta api.SectionMeta, carry Carry) (string, error) {
	return CompileMembers(spec.ItemType, members.guids, *spec.SmartMembers(), spec.Sort, meta, carry)
}

// sameMembersQuery says two filters of members differ at most in the order
// of their GUIDs, which Plex may keep as it likes.
func sameMembersQuery(a, b string) bool {
	norm := func(q string) string {
		ps := pairs(q)
		for i, p := range ps {
			if p.key == "guid" {
				list := strings.Split(p.value, ",")
				slices.Sort(list)
				ps[i].value = strings.Join(list, ",")
			}
		}
		return encode(ps)
	}
	return norm(a) == norm(b)
}

// withdraw is a smart collection of members none of whose members Plex
// holds: its filter would name nothing and match the whole library, so
// none is ever written; the collection the resource recorded, if any, is
// deleted, and one is made once a member is in Plex. A collection another
// resource holds is left to it.
func (s *Syncer) withdraw(ctx context.Context, prev Previous, out *Outcome, total int) error {
	if prev.RatingKey != "" && prev.HeldByOthers[prev.RatingKey] == "" {
		if err := s.PMS.DeleteCollection(ctx, prev.RatingKey); err != nil && !errors.Is(err, api.ErrNotFound) {
			return err
		}
	}
	out.RatingKey, out.Adopted, out.Poster, out.Background = "", false, nil, nil
	out.Labels, out.ContentRating, out.Content, out.ItemCount = nil, "", "", 0
	out.Withdrawn = true
	out.Reason = ReasonWaiting
	out.Message = fmt.Sprintf("none of its %d members is in Plex; the collection is made once one is", total)
	if prev.RatingKey != "" {
		out.Message += fmt.Sprintf(" (deleted ratingKey %s)", prev.RatingKey)
	}
	return nil
}

// findMembers is find for a smart collection of members. The recorded
// collection is its own if smart (a filter's is put right by the sync), and
// is returned as the third result, to be deleted and made afresh, if
// normal. Beside the others of its title it is made, since a smart
// collection is its filter and not its title: a collection of the title
// another resource holds, a normal one or an agent's is none of its
// business. Only after its recorded one is lost does it adopt, among the
// unheld smart collections a person made of the title, the one that holds
// every one of the spec's labels (a person's row label tells its own), and
// only when the spec lists a label; two such are a conflict.
func (s *Syncer) findMembers(ctx context.Context, sectionKey string, spec Spec, ratingKey string, held map[string]string) (*api.Collection, bool, string, error) {
	if ratingKey != "" && held[ratingKey] == "" {
		c, err := s.PMS.Collection(ctx, ratingKey)
		switch {
		case err == nil && c.Subtype == spec.ItemType && c.Smart:
			return &c, false, "", nil
		case err == nil && c.Subtype == spec.ItemType:
			return nil, false, ratingKey, nil
		case err == nil, errors.Is(err, api.ErrNotFound):
			// Deleted in Plex, or the key names something else now.
		default:
			return nil, false, "", err
		}
	}
	if len(spec.Labels) == 0 {
		return nil, false, "", nil
	}
	list, err := s.PMS.Collections(ctx, sectionKey)
	if err != nil {
		return nil, false, "", err
	}
	var matched []api.Collection
	for _, c := range list {
		if !strings.EqualFold(c.Title, spec.Title) || c.Subtype != spec.ItemType || !c.Smart || !c.MadeByPerson() || held[c.RatingKey] != "" {
			continue
		}
		// A listing may omit labels: read the collection itself.
		full, err := s.PMS.Collection(ctx, c.RatingKey)
		switch {
		case errors.Is(err, api.ErrNotFound):
			continue
		case err != nil:
			return nil, false, "", err
		}
		holdsAll := true
		for _, l := range spec.Labels {
			if !slices.ContainsFunc(full.Labels, func(t api.Tag) bool { return strings.EqualFold(t.Tag, l) }) {
				holdsAll = false
				break
			}
		}
		if holdsAll {
			matched = append(matched, full)
		}
	}
	switch len(matched) {
	case 0:
		return nil, false, "", nil
	case 1:
		return &matched[0], true, "", nil
	}
	return nil, false, "", refuse(ReasonConflict, "Plex has %d smart collections titled %q that carry this resource's labels; delete or relabel all but one", len(matched), spec.Title)
}
