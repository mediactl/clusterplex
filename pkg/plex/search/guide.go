package search

// The server's Live TV guide in a search of the library.
//
// Plex answers a search of its Live TV guide on the guide's own path (the
// provider's universalsearch feature, /tv.plex.providers.epg.xmltv:<id>/
// library/search), and nothing of the guide on /library/search, even for a
// search that names livetv among its types (asked of Plex on 2026-12-30 as
// the owner and as a managed member, three searches: no row on the
// library's path asked for livetv alone, and 3, 3 and 31 on the guide's).
// Plex Web asks both paths. Plex for iOS (2026.24.1, build 2364) asks the
// library alone, with livetv among its types, and in six weeks of its own
// log never the guide's: no search in that app finds anything of the
// server's Live TV, the owner's included.
//
// So for that app the divert asks the guide the same words, as the caller,
// and adds its rows after the answer's own, each as Plex wrote it. Plex
// says which guides the caller has (/media/providers, asked as the caller)
// and answers each as that caller, so a caller is shown of the guide what
// Plex shows them of it.

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// liveTV is the search type, and the protocol of a provider, that is
	// the server's Live TV.
	liveTV = "livetv"
	// providersPath is where Plex lists a caller's providers, the Live TV
	// guides among them; guideSearch is the feature of one that answers a
	// search.
	providersPath = "/media/providers"
	guideSearch   = "universalsearch"
	// guideTimeout is how long the guides may take, the list of them and
	// their answers together: a search is answered without them rather
	// than later. A guide answers in one to two and a half seconds, about
	// as long as the library does (measured 2026-12-30).
	guideTimeout = 4 * time.Second
	// maxGuides is the most guides one search asks.
	maxGuides = 4
)

// guidePlatforms are the apps, by X-Plex-Platform, whose search of the
// library gains the guide's rows: those seen to ask the library for Live
// TV and never the guide itself. An app that asks the guide too (Plex Web)
// would show a row twice, and what an app not seen makes of a row it did
// not get before is not known: the cloud's titles threw Plex for iOS's
// whole screen away.
var guidePlatforms = []string{"iOS"}

// asksGuide reports whether a search that names searchTypes, by an app of
// platform, is one the guide's rows are added to.
func asksGuide(platform, searchTypes string) bool {
	if !slices.ContainsFunc(guidePlatforms, func(p string) bool { return strings.EqualFold(p, platform) }) {
		return false
	}
	for t := range strings.SplitSeq(searchTypes, ",") {
		if strings.TrimSpace(t) == liveTV {
			return true
		}
	}
	return false
}

// guideRows are the rows the caller's Live TV guides answer the search
// with, each as Plex wrote it, in the order Plex lists the guides. None
// when the caller has no guide, when none answered in time, and when an
// answer does not read: the search is then answered without them.
func (s *Search) guideRows(ctx context.Context, req *http.Request, q url.Values) []json.RawMessage {
	ctx, cancel := context.WithTimeout(ctx, guideTimeout)
	defer cancel()
	paths := s.guides(ctx, req, q)
	if len(paths) == 0 {
		s.cfg.Logger.DebugContext(ctx, "Plex lists the caller no Live TV guide to search")
		return nil
	}
	// The search as it came, client parameters and all (a browser app
	// sends its token among them), asked for Live TV alone.
	ask := maps.Clone(q)
	ask.Set("searchTypes", liveTV)
	answers := make([][]json.RawMessage, len(paths))
	var wg sync.WaitGroup
	for i, path := range paths {
		wg.Go(func() {
			body, header, ok := s.plex(ctx, req, path+"?"+ask.Encode())
			if !ok || !strings.Contains(header.Get("Content-Type"), "json") {
				s.cfg.Logger.DebugContext(ctx, "a Live TV guide did not answer a search")
				return
			}
			var doc struct {
				MediaContainer *struct {
					SearchResult []json.RawMessage `json:"SearchResult"`
				} `json:"MediaContainer"`
			}
			if json.Unmarshal(body, &doc) != nil || doc.MediaContainer == nil {
				return
			}
			answers[i] = doc.MediaContainer.SearchResult
		})
	}
	wg.Wait()
	var rows []json.RawMessage
	for _, answer := range answers {
		rows = append(rows, answer...)
	}
	return rows
}

// guides are the search paths of the caller's Live TV guides: of each
// provider Plex lists for the caller that speaks livetv, its universalsearch
// feature. The caller's token and client parameters go with the question,
// as they came.
func (s *Search) guides(ctx context.Context, req *http.Request, q url.Values) []string {
	ask := url.Values{}
	for name, values := range q {
		if strings.HasPrefix(name, "X-Plex-") {
			ask[name] = values
		}
	}
	uri := providersPath
	if len(ask) > 0 {
		uri += "?" + ask.Encode()
	}
	body, header, ok := s.plex(ctx, req, uri)
	if !ok || !strings.Contains(header.Get("Content-Type"), "json") {
		s.cfg.Logger.DebugContext(ctx, "Plex did not list the caller's providers for a search")
		return nil
	}
	var doc struct {
		MediaContainer *struct {
			MediaProvider []struct {
				Protocols string `json:"protocols"`
				Feature   []struct {
					Type string `json:"type"`
					Key  string `json:"key"`
				} `json:"Feature"`
			} `json:"MediaProvider"`
		} `json:"MediaContainer"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.MediaContainer == nil {
		return nil
	}
	var paths []string
	for _, provider := range doc.MediaContainer.MediaProvider {
		if !slices.Contains(strings.Split(provider.Protocols, ","), liveTV) {
			continue
		}
		for _, feature := range provider.Feature {
			if feature.Type != guideSearch || !guidePath(feature.Key) || slices.Contains(paths, feature.Key) {
				continue
			}
			if paths = append(paths, feature.Key); len(paths) == maxGuides {
				return paths
			}
		}
	}
	return paths
}

// guidePath reports whether key is a path of this server's to ask a guide's
// search at: a path and nothing more, and not the library's own.
func guidePath(key string) bool {
	return strings.HasPrefix(key, "/") && !strings.HasPrefix(key, "//") && !strings.ContainsAny(key, "?#") && key != libraryPath && key != hubsPath
}

// appended is a search answer with rows after its own results, each as
// written, and its size with them; false, and the answer as it was, when
// it does not read as a search answer.
func appended(answer []byte, rows []json.RawMessage) ([]byte, bool) {
	var doc, mc map[string]json.RawMessage
	if json.Unmarshal(answer, &doc) != nil || json.Unmarshal(doc["MediaContainer"], &mc) != nil {
		return answer, false
	}
	var results []json.RawMessage
	if raw, ok := mc["SearchResult"]; ok && json.Unmarshal(raw, &results) != nil {
		return answer, false
	}
	out, err := rewritten(doc, mc, append(results, rows...))
	if err != nil {
		return answer, false
	}
	return out, true
}

// rewritten is the search answer doc, whose MediaContainer is mc, with
// results for its results and their number for its size.
func rewritten(doc, mc map[string]json.RawMessage, results []json.RawMessage) ([]byte, error) {
	var err error
	if mc["SearchResult"], err = marshal(results); err != nil {
		return nil, err
	}
	if mc["size"], err = marshal(len(results)); err != nil {
		return nil, err
	}
	if doc["MediaContainer"], err = marshal(mc); err != nil {
		return nil, err
	}
	return marshal(doc)
}
