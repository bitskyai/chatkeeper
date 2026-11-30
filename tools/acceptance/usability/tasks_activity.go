//go:build !noslack

package main

import (
	"errors"
	"strings"
	"time"
)

func init() { rebuiltPages["/activity"] = true }

// tasksActivity registers T18 (Activity): "Why was this thread not
// deleted?" answered from Activity in at most two clicks from Home.
func (h *harness) tasksActivity() {
	var kept []message
	ready := h.fixture("T18-kept", func() error {
		// The member scenarios stop the app when they end; open the
		// first home again.
		if h.process == nil {
			if e := h.start(); e != nil {
				return e
			}
		}
		// A thread saved, then kept in Slack: its reaction was removed
		// while the delete waited.
		if e := h.deleteOn(true); e != nil {
			return e
		}
		ref, e := h.thread()
		if e != nil {
			return e
		}
		if e = h.react(h.user, ref[0].TS, true); e != nil {
			return e
		}
		if e = h.waitRow(ref, "Deleting in", 150*time.Second); e != nil {
			return e
		}
		if e = h.react(h.user, ref[0].TS, false); e != nil {
			return e
		}
		if e = h.waitRow(ref, "Kept in Slack", 150*time.Second); e != nil {
			return e
		}
		kept = ref
		return nil
	})
	h.task("T18", func() (string, error) {
		if !ready || len(kept) == 0 {
			return "", errors.New("blocked by failed T18 fixture")
		}
		if e := h.homePage(); e != nil {
			return "", e
		}
		if !h.has("link", "Activity") {
			return h.unavailable("Activity in the navigation")
		}
		if e := h.click("link", "Activity"); e != nil {
			return "", e
		}
		row := h.row(kept)
		if row == "" {
			return h.unavailable("the thread's row on Activity")
		}
		if !strings.Contains(row, "Kept in Slack") || !strings.Contains(strings.ToLower(row), "reaction was removed") {
			// One more click may open the row.
			if h.has("button", kept[0].Text) {
				if e := h.click("button", kept[0].Text); e != nil {
					return "", e
				}
				row = h.row(kept)
			}
		}
		if !strings.Contains(row, "Kept in Slack") || !strings.Contains(strings.ToLower(row), "reaction was removed") {
			return "", errors.New("activity does not say why the thread was kept")
		}
		if h.current.Clicks > 2 {
			return "", errors.New("requires ≤2 clicks")
		}
		return "Activity says the thread was kept because its reaction was removed", nil
	})
}
