package search

// A trial of the cloud's titles for an app that does not ask for media
// outside the library.
//
// It is the instrument the rows and the page of Plex for iOS were found
// with, kept for the next app. That app throws its whole screen away on a
// title as the cloud wrote it, draws a row of the Live TV guide, which is
// not a library item either (guide.go), and logs nothing of why. What sets
// the two rows apart is in the row: a guide row names a library section
// (librarySectionTitle, ID and Key), has an Image list and a summary, and
// names no source; a cloud title has none of the first three and names the
// Discover provider as its source, with a slug and a playableKey. Which of
// those an app cannot do with, or without, is found out on a phone: a Trial
// gives the accounts it names, and no one else, the cloud's titles in a
// search that does not ask for them (includeExternalMedia), whatever the
// app, each reshaped by the steps it lists in place of the rule's own. It
// follows the config file like the rest of the rule, so a round of the
// trial is an edit of the file and one search, with no restart.
//
// What it found (the owner's phone, 2026-12-30): a row without its source
// draws, and nothing else needs changing; the app then asks the server for
// the title's page, which Plex has none of; answered that page, it draws it
// with its own Watchlist button. Both are the rule's own now, with no trial
// (search.go, title.go). Page lists the steps a page's metadata goes
// through for an account on trial, and a step that begins with "@" sets a
// field of the answer's container.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	plexaccounts "github.com/mediactl/clusterplex/pkg/plex/accounts"
)

// Trial is who is on trial and how a title's row is reshaped for them. The
// zero value tries nothing.
type Trial struct {
	// Accounts are the plex.tv ids of the accounts on trial, of those the
	// rule takes in. The owner is never one: the rule leaves the owner
	// out, and plex.tv lists the owner's tokens with no account.
	Accounts []int64
	// Shape is the steps a title's row goes through, in order.
	Shape []Step
	// Page is the steps the metadata of a title's page goes through, and
	// its container the steps that begin with "@".
	Page []Step
}

// takes reports whether account is on trial.
func (t Trial) takes(account plexaccounts.Account) bool {
	return account.ID != 0 && slices.Contains(t.Accounts, account.ID)
}

// Step is one change to the metadata of a title's row.
type Step struct {
	// do is what the step does: drop a field, set one, or one of the
	// named reshapings.
	do string
	// field is the field dropped or set, and value what it is set to.
	field string
	value json.RawMessage
}

// The steps that are named, beside "-field" and "+field=value".
const (
	stepDrop = "drop"
	stepSet  = "set"
	// stepImage gives the row an Image list, as Plex writes one for a
	// library item and a guide row, from its thumb (coverPoster) and art
	// (background).
	stepImage = "image"
	// stepGenre has each Genre name its tag alone, as Plex's rows do: the
	// cloud's carry a key, a filter and more.
	stepGenre = "genre"
	// stepContainer sets a field of a page's container ("@field=value"); a
	// row has none, and the step does nothing to one.
	stepContainer = "container"
)

// ParseShape reads the steps of a trial as the config file lists them:
// "-field" drops a field of the row's metadata; "+field=value" sets one, to
// value read as JSON when it is JSON (a number, true, an object) and as text
// otherwise; "@field=value" sets a field of a page's container the same
// way; "image" and "genre" are the named reshapings.
func ParseShape(steps []string) ([]Step, error) {
	var shape []Step
	for _, s := range steps {
		s = strings.TrimSpace(s)
		switch {
		case s == stepImage || s == stepGenre:
			shape = append(shape, Step{do: s})
		case strings.HasPrefix(s, "-") && len(s) > 1 && !strings.ContainsAny(s[1:], "=+- "):
			shape = append(shape, Step{do: stepDrop, field: s[1:]})
		case strings.HasPrefix(s, "+"), strings.HasPrefix(s, "@"):
			field, value, ok := strings.Cut(s[1:], "=")
			if !ok || field == "" || strings.ContainsAny(field, "+-@ ") {
				return nil, fmt.Errorf("step %q is not %sfield=value", s, s[:1])
			}
			raw := json.RawMessage(value)
			if !json.Valid(raw) {
				var err error
				if raw, err = marshal(value); err != nil {
					return nil, fmt.Errorf("step %q: %w", s, err)
				}
			}
			do := stepSet
			if s[0] == '@' {
				do = stepContainer
			}
			shape = append(shape, Step{do: do, field: field, value: raw})
		default:
			return nil, fmt.Errorf("step %q is not -field, +field=value, @field=value, image or genre", s)
		}
	}
	return shape, nil
}

// reshaped is a title's row with shape applied to its metadata; nil when
// the row does not read, so a row is given as the trial states it or not
// at all.
func reshaped(row json.RawMessage, shape []Step) json.RawMessage {
	var whole, md map[string]json.RawMessage
	if json.Unmarshal(row, &whole) != nil || json.Unmarshal(whole["Metadata"], &md) != nil {
		return nil
	}
	if !apply(md, shape) {
		return nil
	}
	var err error
	if whole["Metadata"], err = marshal(md); err != nil {
		return nil
	}
	out, err := marshal(whole)
	if err != nil {
		return nil
	}
	return out
}

// apply puts md, the metadata of a row or of a page, through shape; false
// when a step could not be written.
func apply(md map[string]json.RawMessage, shape []Step) bool {
	for _, step := range shape {
		switch step.do {
		case stepDrop:
			delete(md, step.field)
		case stepSet:
			md[step.field] = step.value
		case stepImage:
			var images []map[string]string
			for _, from := range [][2]string{{"thumb", "coverPoster"}, {"art", "background"}} {
				var address, title string
				if json.Unmarshal(md[from[0]], &address) != nil || address == "" {
					continue
				}
				_ = json.Unmarshal(md["title"], &title)
				images = append(images, map[string]string{"alt": title, "type": from[1], "url": address})
			}
			if len(images) == 0 {
				continue
			}
			raw, err := marshal(images)
			if err != nil {
				return false
			}
			md["Image"] = raw
		case stepGenre:
			var genres []struct {
				Tag string `json:"tag"`
			}
			if _, ok := md["Genre"]; !ok || json.Unmarshal(md["Genre"], &genres) != nil {
				continue
			}
			raw, err := marshal(genres)
			if err != nil {
				return false
			}
			md["Genre"] = raw
		}
	}
	return true
}

// contained sets, in a page's container mc, the fields shape's "@" steps
// name.
func contained(mc map[string]json.RawMessage, shape []Step) {
	for _, step := range shape {
		if step.do == stepContainer {
			mc[step.field] = step.value
		}
	}
}
