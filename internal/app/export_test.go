package app

import "time"

// SetStandbyReady shortens how long a suspension waits for the step
// connection; the returned func restores it.
func SetStandbyReady(d time.Duration) (restore func()) {
	old := standbyReady
	standbyReady = d
	return func() { standbyReady = old }
}
