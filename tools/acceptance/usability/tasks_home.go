//go:build !noslack

package main

// tasksHome registers T10 and T11 (Home, the capability report, the slow-down notice).
// Pages this area rebuilt are added to rebuiltPages in an init here.
func (h *harness) tasksHome() {}
