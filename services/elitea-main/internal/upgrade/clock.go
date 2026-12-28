package upgrade

import "time"

// SystemClock is the real time.
type SystemClock struct{}

// Now is the time now, in UTC.
func (SystemClock) Now() time.Time { return time.Now().UTC() }
