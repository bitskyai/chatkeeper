package app

import "time"

// SetStandbyReady shortens how long a suspension waits for the step
// connection; the returned func restores it.
func SetStandbyReady(d time.Duration) (restore func()) {
	old := standbyReady
	standbyReady = d
	return func() { standbyReady = old }
}

// SetStandbyClock replaces the clock that times the handover warning.
func SetStandbyClock(now func() time.Time) (restore func()) {
	old := standbyNow
	standbyNow = now
	return func() { standbyNow = old }
}

// SetStandbyPoll changes how often a handover looks at capture's connection.
func SetStandbyPoll(d time.Duration) (restore func()) {
	old := standbyPoll
	standbyPoll = d
	return func() { standbyPoll = old }
}
