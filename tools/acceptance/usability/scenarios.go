//go:build !noslack

package main

import (
	"errors"
	"strings"
	"time"
)

// Each scenario exercises the running app; API calls only arrange the fixture
// and independently observe the result. They never perform ChatKeeper's delete.
func (h *harness) liveScenarios() {
	h.task("6.3-default", func() (string, error) { return h.defaultThread(false) })
	h.task("6.3-cancel", func() (string, error) {
		if e := h.deleteOn(true); e != nil {
			return "", e
		}
		ref, e := h.thread()
		if e != nil {
			return "", e
		}
		if e = h.react(h.user, ref[0].TS, true); e != nil {
			return "", e
		}
		if e = h.waitRow(ref, "Deleting in", 150*time.Second); e != nil {
			return "", e
		}
		if e = h.marker(ref[0].TS, true); e != nil {
			return "", e
		}
		if e = h.react(h.user, ref[0].TS, false); e != nil {
			return "", e
		}
		if e = h.waitRow(ref, "Kept in Slack", 150*time.Second); e != nil {
			return "", e
		}
		if strings.Contains(h.row(ref), "Deleting in") {
			return "", errors.New("save-only thread has a delete chip")
		}
		if e = h.marker(ref[0].TS, false); e != nil {
			return "", e
		}
		if e = h.pause(70 * time.Second); e != nil {
			return "", e
		}
		return "reaction removal preserved all four messages", h.present(ref, true)
	})
	h.task("6.3-non-owner", func() (string, error) {
		if e := h.deleteOn(true); e != nil {
			return "", e
		}
		if e := h.ownerOnly(); e != nil {
			return "", e
		}
		ref, e := h.thread()
		if e != nil {
			return "", e
		}
		if e = h.react(h.second, ref[0].TS, true); e != nil {
			return "", e
		}
		if e = h.pause(150 * time.Second); e != nil {
			return "", e
		}
		if e = h.present(ref, true); e != nil {
			return "", e
		}
		if e = h.archive(ref); !errors.Is(e, errArchiveAbsent) {
			if e == nil {
				return "", errors.New("default non-owner reaction unexpectedly saved")
			}
			return "", e
		}
		if !h.rules() {
			return h.unavailable("Rules page")
		}
		if !h.has("button", "Who") {
			return h.unavailable("anyone picker")
		}
		if e = h.click("button", "Who"); e != nil {
			return "", e
		}
		if !h.has("radio", "Anyone") {
			return h.unavailable("anyone choice")
		}
		if e = h.click("radio", "Anyone"); e != nil {
			return "", e
		}
		if e = h.homePage(); e != nil {
			return "", e
		}
		ref, e = h.thread()
		if e != nil {
			return "", e
		}
		if e = h.react(h.second, ref[0].TS, true); e != nil {
			return "", e
		}
		if e = h.waitRow(ref, "Saved", 150*time.Second); e != nil {
			return "", e
		}
		if e = h.archive(ref); e != nil {
			return "", e
		}
		if strings.Contains(h.row(ref), "Deleting in") {
			return "", errors.New("save-only thread has a delete chip")
		}
		if e = h.marker(ref[0].TS, false); e != nil {
			return "", e
		}
		if e = h.pause(70 * time.Second); e != nil {
			return "", e
		}
		if e = h.present(ref, true); e != nil {
			return "", e
		}
		return "anyone saves; only owners delete", h.ownerOnly()
	})
	h.task("6.3-before-install", func() (string, error) {
		if len(h.baseline) != 4 {
			return "", errors.New("pre-install fixture was not recorded")
		}
		if e := h.archive(h.baseline); e != nil {
			return "", e
		}
		if e := h.present(h.baseline, true); e != nil {
			return "", e
		}
		if e := h.homePage(); e != nil {
			return "", e
		}
		// Nothing ChatKeeper saw dates the reaction: it is not deleted and
		// not kept without a word; a person is asked. An earlier task in
		// this run turns Delete off, which ends the question as kept.
		for deadline := time.Now().Add(refreshWait); ; {
			row := h.row(h.baseline)
			if strings.Contains(row, "Waiting for you: keep or delete?") || strings.Contains(strings.ToLower(row), "delete was turned off before it was deleted") {
				return "pre-install marked thread saved, retained and asked about", nil
			}
			if time.Now().After(deadline) {
				return "", errors.New("pre-install marked thread was neither asked about nor kept")
			}
			if e := h.pause(250 * time.Millisecond); e != nil {
				return "", e
			}
		}
	})
	h.task("6.3-polling", func() (string, error) { return h.pollingScenario() })
	h.task("6.3-crash", func() (string, error) { return h.defaultThread(true) })
	h.task("6.4-delete-off", func() (string, error) {
		if e := h.deleteOn(true); e != nil {
			return "", e
		}
		if !h.rules() {
			return h.unavailable("Rules page")
		}
		if e := h.toggleDelete(); e != nil {
			return "", e
		}
		if e := h.waitText("leaves it in Slack", 5*time.Second); e != nil {
			return "", e
		}
		ref, e := h.thread()
		if e != nil {
			return "", e
		}
		if e = h.react(h.user, ref[0].TS, true); e != nil {
			return "", e
		}
		if e = h.waitRow(ref, "Saved", 150*time.Second); e != nil {
			return "", e
		}
		if e = h.archive(ref); e != nil {
			return "", e
		}
		if strings.Contains(h.row(ref), "Deleting in") {
			return "", errors.New("save-only thread has a delete chip")
		}
		if e = h.marker(ref[0].TS, false); e != nil {
			return "", e
		}
		if e = h.pause(3 * time.Minute); e != nil {
			return "", e
		}
		if e = h.present(ref, true); e != nil {
			return "", e
		}
		if e = h.toggleDelete(); e != nil {
			return "", e
		}
		if !consent(h.text()) {
			return "", errors.New("delete consent absent when enabling")
		}
		if h.has("button", "Continue") {
			if e = h.click("button", "Continue"); e != nil {
				return "", e
			}
		}
		if e = h.pause(70 * time.Second); e != nil {
			return "", e
		}
		if e = h.present(ref, true); e != nil {
			return "", e
		}
		detail, e := h.defaultThread(false)
		if e != nil {
			return "", e
		}
		return detail, h.present(ref, true)
	})
}
func (h *harness) defaultThread(restart bool) (string, error) {
	if e := h.deleteOn(true); e != nil {
		return "", e
	}
	defer h.homePage()
	ref, e := h.thread()
	if e != nil {
		return "", e
	}
	reactedAt := time.Now()
	if e = h.react(h.user, ref[0].TS, true); e != nil {
		return "", e
	}
	captureBudget := 150 * time.Second
	if h.instant {
		captureBudget = 30 * time.Second
	}
	if e = h.waitRow(ref, "Saved", captureBudget); e != nil {
		return "", e
	}
	if e = h.waitRow(ref, "Deleting in", refreshWait); e != nil {
		return "", e
	}
	if e = h.marker(ref[0].TS, true); e != nil {
		return "", e
	}
	if e = h.archive(ref); e != nil {
		return "", e
	}
	if e = h.present(ref, true); e != nil {
		return "", e
	}
	savedAt := time.Now()
	if e = h.snapshot("saved"); e != nil {
		return "", e
	}
	if restart {
		// SIGKILL the real app between the saved state and the due time.
		h.stop()
		if e = h.start(); e != nil {
			return "", errors.New("restart failed")
		}
	}
	// During the first 50 seconds after Saved, all four messages must remain.
	if e = h.pause(time.Until(savedAt.Add(50 * time.Second))); e != nil {
		return "", e
	}
	if e = h.present(ref, true); e != nil {
		return "", errors.New("thread deleted before the one-minute undo window")
	}
	if e = h.waitRow(ref, "Deleted", 100*time.Second); e != nil {
		return "", e
	}
	if !strings.Contains(h.row(ref), "4 messages") {
		return "", errors.New("deleted row does not account for four messages")
	}
	if e = h.deletedAfter(ref, reactedAt.Add(time.Minute)); e != nil {
		return "", e
	}
	if e = h.present(ref, false); e != nil {
		return "", e
	}
	if e = h.archive(ref); e != nil {
		return "", e
	}
	if !h.has("link", "Open saved copy") {
		return "", errors.New("saved copy does not open from dashboard")
	}
	if e = h.clickRow(ref, "link", "Open saved copy"); e != nil {
		return "", e
	}
	for _, m := range ref {
		if !strings.Contains(h.text(), m.Text) {
			return "", errors.New("saved viewer lost a message")
		}
	}
	if !strings.Contains(strings.ToLower(h.text()), "deleted") {
		return "", errors.New("saved viewer lacks deleted marker")
	}
	h.lastDeleted = ref
	if restart {
		if e = h.once(ref); e != nil {
			return "", e
		}
	}
	return "four messages independently absent from replies/history; verified archive and viewer intact", nil
}
