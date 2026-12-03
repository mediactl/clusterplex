package users

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Syncer is one pass's work on plex.tv and Plex.
type Syncer struct {
	PMS PMS
	TV  *Client
	Now func() time.Time
}

// world is what one pass read: the server, its catalog, plex.tv's users and
// the pending invites to this server. Every user of the pass is judged
// against the same snapshot, which keeps plex.tv's calls to one list of
// each.
type world struct {
	srv      Server
	catalog  []Library
	sections []Section
	users    []User
	invites  []Invite

	tv     *Client
	mu     sync.Mutex
	shares map[int64][]Section
}

// load reads PMS and plex.tv for a pass: the identity, the catalog and
// plex.tv's ids for its sections, the users and the pending invites.
func (s *Syncer) load(ctx context.Context) (*world, error) {
	w := &world{tv: s.TV, shares: map[int64][]Section{}}
	var err error
	if w.srv, err = s.PMS.Server(ctx); err != nil {
		return nil, fmt.Errorf("read Plex's identity: %w", err)
	}
	if w.catalog, err = s.PMS.Catalog(ctx); err != nil {
		return nil, fmt.Errorf("read Plex's libraries: %w", err)
	}
	if w.sections, err = s.TV.ServerSections(ctx, w.srv.MachineID); err != nil {
		return nil, fmt.Errorf("read the server's sections from plex.tv: %w", err)
	}
	for i := range w.catalog {
		for _, sec := range w.sections {
			if sec.Key == w.catalog[i].Key {
				w.catalog[i].ID = sec.ID
			}
		}
	}
	if w.users, err = s.TV.ListUsers(ctx); err != nil {
		return nil, fmt.Errorf("list plex.tv users: %w", err)
	}
	all, err := s.TV.ListPendingInvites(ctx)
	if err != nil {
		return nil, fmt.Errorf("list plex.tv invites: %w", err)
	}
	for _, inv := range all {
		if w.invitesThisServer(inv) {
			w.invites = append(w.invites, inv)
		}
	}
	return w, nil
}

// invitesThisServer is whether a pending invite is to this server. The
// owner's invites list names no server except by <Server name>, so an invite
// that names servers is this one's when one is called the server's
// friendlyName (or has its machineIdentifier); one that names none is taken
// as this server's when it was sent with a server at all. Best effort: an
// owner with several servers of one name, or an invite that names none, is
// the case it can get wrong.
func (w *world) invitesThisServer(inv Invite) bool {
	if len(inv.Servers) == 0 {
		return inv.Server
	}
	for _, s := range inv.Servers {
		if s.MachineIdentifier != "" && s.MachineIdentifier == w.srv.MachineID {
			return true
		}
		if s.MachineIdentifier == "" && w.srv.Name != "" && strings.EqualFold(s.Name, w.srv.Name) {
			return true
		}
	}
	return false
}

// shareOn is the user's share of this server, or nil.
func (w *world) shareOn(u *User) *UserServer {
	if u == nil {
		return nil
	}
	for i := range u.Servers {
		if u.Servers[i].MachineIdentifier == w.srv.MachineID {
			return &u.Servers[i]
		}
	}
	return nil
}

// match is the plex.tv user an account names and the pending invite to it,
// either may be nil: by the id a status recorded first, else the username or
// email, case folded.
func (w *world) match(account string, id int64) (*User, *Invite) {
	account = strings.TrimSpace(account)
	named := func(username, email string) bool {
		return strings.EqualFold(username, account) || email != "" && strings.EqualFold(email, account)
	}
	var user *User
	if id != 0 {
		for i := range w.users {
			if w.users[i].ID == id {
				user = &w.users[i]
			}
		}
	}
	for i := range w.users {
		if user == nil && named(w.users[i].Username, w.users[i].Email) {
			user = &w.users[i]
		}
	}
	for i := range w.invites {
		if named(w.invites[i].Username, w.invites[i].Email) {
			return user, &w.invites[i]
		}
	}
	return user, nil
}

// shared is a share's sections, those it holds marked Shared; read once a
// pass.
func (w *world) shared(ctx context.Context, shareID int64) ([]Section, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s, ok := w.shares[shareID]; ok {
		return s, nil
	}
	s, err := w.tv.SharedServer(ctx, w.srv.MachineID, shareID)
	if err != nil {
		return nil, err
	}
	w.shares[shareID] = s
	return s, nil
}

// resolve is the library ids a share names, by title: every library when it
// names none. missing are the titles the server has no library of.
func (w *world) resolve(titles []string) (ids []int64, names, missing []string) {
	if len(titles) == 0 {
		for _, l := range w.catalog {
			if l.ID != 0 {
				ids, names = append(ids, l.ID), append(names, l.Title)
			}
		}
		return ids, names, nil
	}
	for _, t := range titles {
		i := slices.IndexFunc(w.catalog, func(l Library) bool { return l.ID != 0 && strings.EqualFold(l.Title, t) })
		if i < 0 {
			missing = append(missing, t)
			continue
		}
		if !slices.Contains(ids, w.catalog[i].ID) {
			ids, names = append(ids, w.catalog[i].ID), append(names, w.catalog[i].Title)
		}
	}
	return ids, names, missing
}

// library is the catalog's library of a plex.tv section id or, failing
// that, key.
func (w *world) library(sec Section) (Library, bool) {
	for _, l := range w.catalog {
		if l.ID != 0 && l.ID == sec.ID {
			return l, true
		}
	}
	for _, l := range w.catalog {
		if sec.Key != "" && l.Key == sec.Key {
			return l, true
		}
	}
	return Library{}, false
}

// userLibraries are the sections a share holds as the status lists them: each
// with the catalog's ratings that pass the user's filter for its type.
func (w *world) userLibraries(held []Section, r *Restrictions) []UserLibrary {
	var out []UserLibrary
	for _, sec := range held {
		lib, ok := w.library(sec)
		ul := UserLibrary{Title: sec.Title, Type: sec.Type}
		if ok {
			ul.Title, ul.Type = lib.Title, lib.Type
			var f *Filter
			if r != nil {
				switch lib.Type {
				case "movie":
					f = r.Movies
				case "show":
					f = r.Television
				}
			}
			for _, rt := range lib.Ratings {
				if f.Passes(rt) {
					ul.Ratings = append(ul.Ratings, rt)
				}
			}
			ul.Ratings = capped(ul.Ratings, maxRatings)
		}
		out = append(out, ul)
	}
	return capped(out, maxLibraries)
}
