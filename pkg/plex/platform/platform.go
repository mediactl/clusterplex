// Package platform bounds what a Plex client says its platform is, so a
// metric can be labelled by it.
package platform

import "strings"

// known are the X-Plex-Platform values kept as a label.
var known = map[string]string{}

func init() {
	for _, p := range []string{
		"iOS", "Android", "tvOS", "Roku", "Chrome", "Safari", "Firefox", "Microsoft Edge", "Opera",
		"macOS", "Windows", "Linux", "webOS", "Tizen", "Xbox", "PlayStation", "Chromecast", "Kodi",
		"Plex Home Theater", "Konvergo", "Alexa", "Sonos", "Vizio", "Netcast",
	} {
		known[strings.ToLower(p)] = p
	}
}

// Label is the label for a client's X-Plex-Platform: the platform as Plex
// spells it when it is one of the known ones, "none" when the client named
// none, and "other" for any other, so a client cannot grow the series by
// naming itself.
func Label(p string) string {
	if p == "" {
		return "none"
	}
	if name, ok := known[strings.ToLower(p)]; ok {
		return name
	}
	return "other"
}
