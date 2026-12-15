package mediaproxy

// HoldsPath is the manager endpoint that says whether its Plex holds a
// session: ?live=<id> for a Live TV session, ?transcode=<id> for a
// transcode. It answers 200 when it does, 404 when it does not, and 502
// when its Plex could not be asked.
const HoldsPath = "/internal/holds"
