//go:build !noslack

package main

// tasksPickers registers T13 and T14 (the emoji and people pickers).
// Pages this area rebuilt are added to rebuiltPages in an init here.
func (h *harness) tasksPickers() {}
