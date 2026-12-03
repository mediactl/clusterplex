package users

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// matched are the plex.tv users and invites the PlexUsers name.
type matched struct {
	users   map[int64]bool
	invites map[int64]bool
}

// matchedBy is every plex.tv user and pending invite a PlexUser accounts for
// -- one being deleted too -- so that the rest are another's.
func (w *world) matchedBy(objs []*userRef) matched {
	m := matched{users: map[int64]bool{}, invites: map[int64]bool{}}
	for _, o := range objs {
		u, inv := w.match(o.Account, o.ID)
		if u != nil {
			m.users[u.ID] = true
		}
		if inv != nil {
			m.invites[inv.ID] = true
		}
	}
	return m
}

// userRef is what matching a PlexUser takes of it.
type userRef struct {
	Account string
	ID      int64
}

// syncSharing is a PlexSharing's new status: the server, its owner, the
// library catalog and the shares no PlexUser declares (the design's
// step 4). prev is the status it had, kept where plex.tv or Plex does not
// answer.
func (s *Syncer) syncSharing(ctx context.Context, w *world, loadErr error, prev SharingStatus, gen int64, m matched) (SharingStatus, Verdict) {
	st := prev
	st.ObservedGeneration = gen
	if loadErr != nil {
		return st, Verdict{Reason: ReasonPlexUnavailable, Message: loadErr.Error()}
	}
	owner, err := s.TV.Owner(ctx)
	if err != nil {
		// The owner's name is a label: it never fails the pass.
		owner = prev.Owner
	}
	libs := make([]LibraryStatus, 0, len(w.catalog))
	for _, l := range w.catalog {
		libs = append(libs, LibraryStatus{
			Key: l.Key, ID: l.ID, Title: l.Title, Type: l.Type,
			Ratings: capped(l.Ratings, maxRatings), Labels: capped(l.Labels, maxLabels),
		})
	}
	var unmanaged []UnmanagedUser
	for _, u := range w.users {
		srv := w.shareOn(&u)
		if srv == nil || m.users[u.ID] {
			continue
		}
		row := UnmanagedUser{ID: u.ID, Username: u.Username, Title: u.Title, Email: u.Email, Thumb: u.Thumb, Home: u.Home, State: StateInvited}
		var titles []string
		if !srv.Pending {
			row.State = StateActive
			held, err := w.shared(ctx, srv.ID)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return prev2(prev, gen, err)
			}
			for _, sec := range held {
				if sec.Shared {
					titles = append(titles, sec.Title)
				}
			}
		}
		row.Share = shareOf(capped(titles, maxLibraries), settingsOf(u))
		unmanaged = append(unmanaged, row)
	}
	for _, inv := range w.invites {
		if m.invites[inv.ID] {
			continue
		}
		unmanaged = append(unmanaged, UnmanagedUser{
			ID: inv.ID, Username: inv.Username, Title: inv.Title, Email: inv.Email, Thumb: inv.Thumb, Home: inv.Home, State: StateInvited,
		})
	}
	slices.SortFunc(unmanaged, func(a, b UnmanagedUser) int {
		return cmp.Or(strings.Compare(strings.ToLower(cmp.Or(a.Username, a.Email)), strings.ToLower(cmp.Or(b.Username, b.Email))), cmp.Compare(a.ID, b.ID))
	})
	st.Server = &ServerIdentity{Name: w.srv.Name, MachineIdentifier: w.srv.MachineID}
	st.Owner = owner
	st.Libraries = capped(libs, maxLibraries)
	st.Unmanaged = capped(unmanaged, maxUnmanaged)
	msg := fmt.Sprintf("read %d libraries, %d users and %d pending invites of %q", len(libs), len(w.users), len(w.invites), w.srv.Name)
	return st, Verdict{Reason: ReasonSynced, Message: msg}
}

func prev2(prev SharingStatus, gen int64, err error) (SharingStatus, Verdict) {
	prev.ObservedGeneration = gen
	return prev, Verdict{Reason: ReasonPlexUnavailable, Message: err.Error()}
}
