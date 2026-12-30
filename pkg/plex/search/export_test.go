package search

import "time"

// SetClock has s read the time from now.
func (s *Search) SetClock(now func() time.Time) { s.now = now }

// CacheFor is how long the cloud's answer to one question is kept, and
// DownAfter failures in a row leave the cloud unasked for DownFor.
const (
	CacheFor  = cacheFor
	DownAfter = downAfter
	DownFor   = downFor
)

// RatingFor is how long a title's content rating is kept, and UnratedFor
// one the cloud gave none for.
const (
	RatingFor  = ratingFor
	UnratedFor = unratedFor
)
