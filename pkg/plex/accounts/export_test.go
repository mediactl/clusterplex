package accounts

import "time"

// SetClock has d read the time from now.
func (d *Directory) SetClock(now func() time.Time) { d.now = now }

// MissEvery is how often a token the lists do not name has them read again.
const MissEvery = missEvery
