package users

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func epoch(sec int64) *metav1.Time {
	if sec <= 0 {
		return nil
	}
	t := metav1.NewTime(time.Unix(sec, 0).UTC())
	return &t
}

// unavailable is the status of a sync plex.tv or Plex did not answer: what
// the last one recorded, kept, and the condition that says so. Leaving
// a field out of an apply would release it.
func unavailable(prev UserStatus, err error) (UserStatus, Verdict) {
	return prev, Verdict{Reason: ReasonPlexUnavailable, Message: err.Error()}
}

// syncUser brings one PlexUser's share to its spec and returns its new
// status: the design's step 3. At most one invite is sent per generation
// (status.invitedGeneration); a share no PlexUser declares is never touched
// because this reads one user at a time.
func (s *Syncer) syncUser(ctx context.Context, w *world, u *unstructured.Unstructured) (UserStatus, Verdict) {
	prev := StatusOf[UserStatus](u)
	gen := u.GetGeneration()
	spec, err := SpecOf(u)
	if err != nil {
		st := prev
		st.ObservedGeneration = gen
		st.State = StateFailed
		return st, Verdict{Reason: ReasonRefused, Message: err.Error()}
	}
	st := prev
	st.ObservedGeneration = gen
	tvu, inv := w.match(spec.Account, prev.ID)
	switch {
	case tvu != nil:
		st.ID, st.Username, st.Title, st.Email, st.Thumb, st.Home = tvu.ID, tvu.Username, tvu.Title, tvu.Email, tvu.Thumb, tvu.Home
	case inv != nil:
		st.Username, st.Title, st.Email, st.Thumb, st.Home = inv.Username, inv.Title, inv.Email, inv.Thumb, inv.Home
	}
	srv := w.shareOn(tvu)
	st.LastSeenAt = nil
	if srv != nil {
		st.LastSeenAt = epoch(srv.LastSeenAt)
	}

	// A Home member is not managed: its share is Plex Home's, not a friend's.
	if (tvu != nil && tvu.Home) || (tvu == nil && inv != nil && inv.Home) {
		st.State, st.Libraries, st.Observed = StateFailed, nil, nil
		return st, Verdict{Reason: ReasonRefused, Message: "the account is a Plex Home user; Home users are not managed yet, and cluster-plex changes nothing about it"}
	}

	if spec.Expires != nil && !spec.Expires.Time.After(s.now()) {
		if err := s.remove(ctx, w, srv, inv); err != nil {
			return unavailable(prev, err)
		}
		st.State, st.Libraries, st.Observed, st.LastSeenAt = StateExpired, nil, nil, nil
		return st, Verdict{Reason: ReasonExpired, Message: "the share expired " + spec.Expires.UTC().Format(time.RFC3339) + " and is removed"}
	}

	ids, _, missing := w.resolve(spec.Share.Libraries)
	if len(missing) > 0 {
		have := make([]string, 0, len(w.catalog))
		for _, l := range w.catalog {
			have = append(have, fmt.Sprintf("%q", l.Title))
		}
		return st, Verdict{Reason: ReasonLibraryNotFound, Message: fmt.Sprintf("the server has no library titled %s (it has %s); nothing was sent to plex.tv", quoted(missing), strings.Join(have, ", "))}
	}
	want := spec.Share.settings()

	switch {
	case srv != nil && !srv.Pending:
		return s.syncShare(ctx, w, st, prev, tvu, srv, ids, want)
	case srv != nil || inv != nil:
		// A pending invite is not edited: the share is brought to the spec
		// once it is accepted.
		st.State, st.Libraries, st.Observed = StateInvited, nil, nil
		if st.InvitedGeneration == 0 {
			st.InvitedGeneration = gen
			st.InvitedAt = invitedAt(inv, s.now())
		}
		return st, Verdict{Reason: ReasonInvited, Message: "the invite is sent and not yet accepted"}
	}

	// No share and no invite.
	st.State, st.Libraries, st.Observed = "", nil, nil
	if st.InvitedGeneration == gen || prev.ObservedGeneration == gen && slices.Contains([]string{StateActive, StateRemoved, StateDeclined}, prev.State) {
		switch prev.State {
		case StateActive, StateRemoved:
			st.State = StateRemoved
			return st, Verdict{Reason: ReasonRemoved, Message: "the share is gone from plex.tv (the user left, or it was removed in Plex Web); none is sent again until the spec changes"}
		case StateFailed:
			st.State = StateFailed
			msg := "plex.tv refused the invite"
			if c := syncedOf(prev); c != nil && c.Message != "" {
				msg = c.Message
			}
			return st, Verdict{Reason: ReasonRefused, Message: msg}
		}
		st.State = StateDeclined
		return st, Verdict{Reason: ReasonDeclined, Message: "the invite sent for this generation is gone without a share (declined, or cancelled in Plex Web); none is sent again until the spec changes"}
	}
	req := InviteRequest{SectionIDs: ids, Email: strings.TrimSpace(spec.Account), Settings: want}
	if tvu != nil {
		// A friend who has none of this server's: invited by id.
		req.UserID, req.Email = tvu.ID, ""
	}
	// The generation is recorded for an invite plex.tv refused too: it is
	// not asked again until the spec changes. A failure that says nothing
	// of the request (plex.tv down, a 429) is asked again at the next pass.
	err = s.TV.Invite(ctx, w.srv.MachineID, req)
	switch {
	case err == nil:
		now := metav1.NewTime(s.now().UTC())
		st.State, st.InvitedAt, st.InvitedGeneration = StateInvited, &now, gen
		return st, Verdict{Reason: ReasonInvited, Message: "invited " + spec.Account + " to " + w.srv.Name}
	case Refused(err):
		st.State, st.InvitedGeneration = StateFailed, gen
		return st, Verdict{Reason: ReasonRefused, Message: "plex.tv refused the invite: " + err.Error()}
	}
	return unavailable(prev, err)
}

// syncShare is an accepted share: its sections, then its settings, brought
// to the spec.
func (s *Syncer) syncShare(ctx context.Context, w *world, st, prev UserStatus, tvu *User, srv *UserServer, ids []int64, want Settings) (UserStatus, Verdict) {
	held, err := w.shared(ctx, srv.ID)
	if err != nil {
		return unavailable(prev, err)
	}
	var heldIDs []int64
	for _, sec := range held {
		if sec.Shared {
			heldIDs = append(heldIDs, sec.ID)
		}
	}
	var changed []string
	if !sameIDs(heldIDs, ids) {
		if err := s.TV.UpdateSections(ctx, w.srv.MachineID, srv.ID, ids); err != nil {
			return unavailable(prev, err)
		}
		changed = append(changed, "libraries")
		heldIDs = ids
	}
	cur := settingsOf(*tvu)
	if !cur.equal(want) {
		if err := s.TV.UpdateSettings(ctx, tvu.ID, want); err != nil {
			return unavailable(prev, err)
		}
		changed = append(changed, "features and restrictions")
		cur = want
	}
	var now []Section
	for _, sec := range held {
		if slices.Contains(heldIDs, sec.ID) {
			now = append(now, sec)
		}
	}
	// The sections an update added are not in held: take them from the
	// server's.
	for _, id := range heldIDs {
		if !slices.ContainsFunc(now, func(x Section) bool { return x.ID == id }) {
			if i := slices.IndexFunc(w.sections, func(x Section) bool { return x.ID == id }); i >= 0 {
				now = append(now, w.sections[i])
			}
		}
	}
	observedTitles := make([]string, 0, len(now))
	for _, sec := range now {
		observedTitles = append(observedTitles, sec.Title)
	}
	obs := shareOf(capped(observedTitles, maxLibraries), cur)
	st.State = StateActive
	st.Observed = &obs
	st.Libraries = w.userLibraries(now, obs.Restrictions)
	msg := "plex.tv holds the share the spec states"
	if len(changed) > 0 {
		msg = "brought plex.tv's " + strings.Join(changed, " and ") + " to the spec"
	}
	return st, Verdict{Reason: ReasonSynced, Message: msg}
}

// remove ends a share or cancels an invite, whichever the account has.
func (s *Syncer) remove(ctx context.Context, w *world, srv *UserServer, inv *Invite) error {
	if srv != nil {
		if err := s.TV.RemoveShare(ctx, w.srv.MachineID, srv.ID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	if inv != nil {
		if err := s.TV.CancelInvite(ctx, *inv); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// removeUser is a deleted PlexUser's share removed, or its invite cancelled; a
// 404 counts as done. Its error keeps the finalizer.
func (s *Syncer) removeUser(ctx context.Context, w *world, u *unstructured.Unstructured) error {
	account, _, _ := unstructured.NestedString(u.Object, "spec", "account")
	prev := StatusOf[UserStatus](u)
	tvu, inv := w.match(account, prev.ID)
	if tvu != nil && tvu.Home {
		return nil // never touched
	}
	return s.remove(ctx, w, w.shareOn(tvu), inv)
}

func invitedAt(inv *Invite, now time.Time) *metav1.Time {
	if inv != nil {
		if t := epoch(inv.CreatedAt); t != nil {
			return t
		}
	}
	t := metav1.NewTime(now.UTC())
	return &t
}

func syncedOf(st UserStatus) *metav1.Condition {
	for i := range st.Conditions {
		if st.Conditions[i].Type == conditionSynced {
			return &st.Conditions[i]
		}
	}
	return nil
}

func sameIDs(a, b []int64) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

func quoted(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, ", ")
}
