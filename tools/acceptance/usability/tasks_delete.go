//go:build !noslack

package main

// tasksDelete registers T15 (a waiting delete across a workflow change).
// Pages this area rebuilt are added to rebuiltPages in an init here.
func (h *harness) tasksDelete() {}
