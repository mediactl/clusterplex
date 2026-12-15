package mediaproxy

import (
	"net/http"
	"strings"
)

// sessionHeaders identify a client, the one every request of a play
// carries first.
//
// Plex caches state in each server process's memory and there is no bus to
// invalidate it, so a client whose requests move between pods sees its own
// changes come and go. Pinning a client to one pod avoids that without trying
// to share memory. The client identifier is per device and rides on every
// request a player makes, the transcode's start and its timeline reports
// alike; the session identifier is per playback and not every request of a
// play names it, so it only stands in when the device is not named.
var sessionHeaders = []string{
	"X-Plex-Client-Identifier",
	"X-Plex-Session-Identifier",
	"X-Plex-Device-Name",
}

// SessionKey returns a stable identifier for the client behind a request, or
// "" when it carries nothing to identify it.
//
// The client comes first. A play is a transcode's decision and start, which
// name the transcode on the query string (session=), and the player's
// timeline reports, which name only the item and the client: PMS makes the
// play's session from whichever of them reaches it first, so they have to
// reach the same pod. Keyed by the transcode, the start went where the
// transcode's id hashed and the timeline where the device did, and the play
// was split over two pods (talos, 2026-12-15).
//
// A transcode's segments name it only in the path
// (/video/:/transcode/universal/session/<id>/...), often with nothing else: a
// player fetching the segments a playlist lists sends no Plex headers. They
// are keyed by the transcode, and the proxy finds the pod running it
// (Route.Transcode) rather than trusting the hash.
//
// Plex clients send the identifiers as headers, or on the query string of a
// URL handed to a media player that cannot set headers, so both are checked.
// The header wins when both are present.
func SessionKey(r *http.Request) string {
	query := r.URL.Query()
	for _, name := range sessionHeaders {
		if v := strings.TrimSpace(r.Header.Get(name)); v != "" {
			return v
		}
	}
	for _, name := range sessionHeaders {
		if v := strings.TrimSpace(query.Get(name)); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(query.Get("session")); v != "" {
		return v
	}
	return transcodeSession(r.URL.Path)
}

// transcodeSession returns the session a transcode path names, as in
// /video/:/transcode/universal/session/<id>/base/00001.ts or
// /music/:/transcode/universal/session/<id>/..., or "" for any other path.
func transcodeSession(path string) string {
	_, rest, ok := strings.Cut(path, "/:/transcode/")
	if !ok {
		return ""
	}
	_, rest, ok = strings.Cut("/"+rest, "/session/")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	return strings.TrimSpace(id)
}

// Route is what a request says about the Plex it has to reach.
type Route struct {
	// Key hashes the request onto a pod when nothing pins it
	// (SessionKey).
	Key string
	// Live is the Live TV session the request reads or reports on: in its
	// path (/livetv/sessions/<id>/...), or named by its path= or key= query
	// parameter, as a transcode of it and a player's timeline do. A live
	// session exists only in the Plex that tuned it.
	Live string
	// Transcode is the transcode session the request starts or reads.
	Transcode string
}

// RouteOf reads a request's Route.
//
// A Live TV play cannot be pinned by a hash: the tune that makes the live
// session names neither it nor the transcode that later plays it, and the
// live session's id and the transcode's are unrelated values (PMS's own
// transcoder jobs, pkg/video/testdata/plex-video-jobs.jsonl). So Live and
// Transcode are carried for the caller to find the pod that holds them.
func RouteOf(r *http.Request) Route {
	query := r.URL.Query()
	rt := Route{Key: SessionKey(r), Transcode: strings.TrimSpace(query.Get("session"))}
	if rt.Transcode == "" {
		rt.Transcode = transcodeSession(r.URL.Path)
	}
	for _, s := range []string{r.URL.Path, query.Get("path"), query.Get("key")} {
		if id := liveSession(s); id != "" {
			rt.Live = id
			break
		}
	}
	return rt
}

// liveSession returns the live session s names, as in
// /livetv/sessions/<id>/<key>/index.m3u8 or /livetv/sessions/<id>, or "".
func liveSession(s string) string {
	_, rest, ok := strings.Cut(s, "/livetv/sessions/")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	id, _, _ = strings.Cut(id, "?")
	return strings.TrimSpace(id)
}
