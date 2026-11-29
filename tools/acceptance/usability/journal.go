//go:build !noslack

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// The parent process observes all delete requests across SIGKILL/restart. Retry
// metadata in the app journal is not an exactly-once API invocation counter.
func (h *harness) once(ref []message) error {
	check := func() error {
		h.traceMu.Lock()
		defer h.traceMu.Unlock()
		for _, m := range ref {
			if h.deleteCalls[m.TS] != 1 {
				return errors.New("expected exactly one delete request per timestamp across crash/restart")
			}
		}
		return nil
	}
	if e := check(); e != nil {
		return e
	}
	if e := h.pause(70 * time.Second); e != nil {
		return e
	}
	if e := check(); e != nil {
		return e
	}
	h.traceMu.Lock()
	b, e := json.MarshalIndent(h.deleteCalls, "", "  ")
	h.traceMu.Unlock()
	if e != nil {
		return e
	}
	return os.WriteFile(filepath.Join(h.out, "delete-calls.json"), b, 0600)
}

func (h *harness) deletedAfter(ref []message, minimum time.Time) error {
	h.traceMu.Lock()
	defer h.traceMu.Unlock()
	for _, m := range ref {
		at, ok := h.deleteAt[m.TS]
		if !ok || at.Before(minimum) {
			return errors.New("delete request occurred before the one-minute window or was not observed")
		}
	}
	return nil
}
