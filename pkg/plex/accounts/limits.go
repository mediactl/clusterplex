package accounts

import (
	"net/url"
	"slices"
	"strings"
)

// The keys of a share's filter string that bear on a title: the content
// ratings and the labels it allows or leaves out.
const (
	keyAllowRatings   = "contentRating"
	keyExcludeRatings = "contentRating!"
	keyAllowLabels    = "label"
)

// Filter is one filter string of a share (plex.tv's filterAll, filterMovies
// or filterTelevision), as far as it can be held to a title that is not in
// the library.
//
// plex.tv writes a restriction profile there too, as the ratings it allows:
// on the owner's Home, 2026-12-30, the member under Younger Kid had
// "contentRating=G%2CTV-G%2CTV-Y%2Cgb%2FUc%2C..." as both filterMovies and
// filterTelevision, and no other field said what the profile allows.
type Filter struct {
	// AllowRatings are the only content ratings the account is shown, when
	// there are any: a title with another rating, or with none, is not.
	AllowRatings []string
	// ExcludeRatings are content ratings the account is not shown.
	ExcludeRatings []string
	// NeedsLabel is a filter that shows only what carries one of some
	// labels. A label is the library's own: nothing outside it has one.
	NeedsLabel bool
}

// Limits are the filters a share puts on one kind of title. Every one of
// them holds; none is no limit.
type Limits []Filter

// ParseLimits reads filter strings as plex.tv writes them: parts joined by
// "|", each a key, "=" and its values, the values form-encoded and joined by
// a comma, escaped or not. A string that limits nothing this package can
// hold a title to (a label left out: no title outside the library has one)
// adds no Filter.
func ParseLimits(filters ...string) Limits {
	var out Limits
	for _, s := range filters {
		var f Filter
		for part := range strings.SplitSeq(s, "|") {
			key, val, ok := strings.Cut(part, "=")
			if !ok || val == "" {
				continue
			}
			switch key {
			case keyAllowRatings:
				f.AllowRatings = values(val)
			case keyExcludeRatings:
				f.ExcludeRatings = values(val)
			case keyAllowLabels:
				f.NeedsLabel = true
			}
		}
		if len(f.AllowRatings) > 0 || len(f.ExcludeRatings) > 0 || f.NeedsLabel {
			out = append(out, f)
		}
	}
	return out
}

// values are the values of one part of a filter string.
func values(s string) []string {
	s = strings.NewReplacer("%2C", ",", "%2c", ",").Replace(s)
	var out []string
	for v := range strings.SplitSeq(s, ",") {
		if un, err := url.QueryUnescape(v); err == nil {
			v = un
		}
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// NeedsLabel reports whether a title must carry a label to be shown, which
// none outside the library does.
func (l Limits) NeedsLabel() bool {
	return slices.ContainsFunc(l, func(f Filter) bool { return f.NeedsLabel })
}

// NeedsRating reports whether a title's content rating decides if it is
// shown.
func (l Limits) NeedsRating() bool {
	return slices.ContainsFunc(l, func(f Filter) bool { return len(f.AllowRatings) > 0 || len(f.ExcludeRatings) > 0 })
}

// Allows reports whether a title of the content rating may be shown, as far
// as ratings go, by the rule Plex holds the library's own titles to: under
// a list of allowed ratings a title with none is not shown. Empty is a
// title with no rating.
func (l Limits) Allows(rating string) bool {
	rating = strings.TrimSpace(rating)
	same := func(r string) bool { return strings.EqualFold(r, rating) }
	for _, f := range l {
		if len(f.AllowRatings) > 0 && (rating == "" || !slices.ContainsFunc(f.AllowRatings, same)) {
			return false
		}
		if rating != "" && slices.ContainsFunc(f.ExcludeRatings, same) {
			return false
		}
	}
	return true
}
