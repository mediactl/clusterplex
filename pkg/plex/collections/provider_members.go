package collections

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

// membersPath is the route under each of clustarr's provider roots that
// answers a named Movie's or Series' guid (clustarr ui/plex.MembersPath).
const membersPath = "/library/members"

// membersBatch is how many names one request asks for.
const membersBatch = 100

// memberKinds' Plex types, as the members route answers them.
var memberTypeKinds = map[string]string{"movie": "Movie", "show": "Series"}

// ProviderMembers resolves members by asking clustarr's metadata
// provider, as a TMDB collection's items are asked of it (ProviderCatalog):
// each root answers the names of its kind with the guid it answers Plex
// with. Since clustarr's library store (ADR-0024) a Movie or Series is a
// row, not a Kubernetes object, so DynamicMembers finds none (talos,
// 2026-12-16).
type ProviderMembers struct {
	ProviderCatalog
}

var _ MemberResolver = ProviderMembers{}

// GUIDs asks every root for every name; a root answers only its own
// kind's. A root without the route (an older clustarr) answers none. Any
// other failure fails the call, so a sync never acts on a partial answer.
func (p ProviderMembers) GUIDs(ctx context.Context, _ string, members []Member) (map[Member]string, error) {
	out := make(map[Member]string, len(members))
	var names []string
	seen := map[string]bool{}
	for _, m := range members {
		if _, ok := memberKinds[m.Kind]; ok && !seen[m.Name] {
			seen[m.Name] = true
			names = append(names, m.Name)
		}
	}
	if len(names) == 0 {
		return out, nil
	}
	if len(p.Providers) == 0 {
		return nil, errors.New("no clustarr metadata provider is configured (plex.metadataProviders)")
	}
	want := make(map[Member]bool, len(members))
	for _, m := range members {
		want[m] = true
	}
	for _, base := range p.Providers {
		base = strings.TrimRight(base, "/")
		for start := 0; start < len(names); start += membersBatch {
			q := url.Values{"name": names[start:min(start+membersBatch, len(names))]}
			var page providerPage
			err := p.get(ctx, base+membersPath+"?"+q.Encode(), 0, &page)
			if errors.Is(err, ErrNoSuchCollection) {
				break
			}
			if err != nil {
				return nil, err
			}
			for _, e := range page.MediaContainer.Metadata {
				m := Member{Kind: memberTypeKinds[e.text("type")], Name: e.text("name")}
				if guid := e.text("guid"); want[m] && guid != "" {
					if _, done := out[m]; !done {
						out[m] = guid
					}
				}
			}
		}
	}
	return out, nil
}
