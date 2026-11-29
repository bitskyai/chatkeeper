//go:build !noslack

package main

import (
	"errors"
	"os"
	"strings"
	"time"
)

func (h *harness) memberScenarios() {
	// A second fresh home is essential: changing the installer of an existing
	// workspace would skip exactly the first-time consent T9 measures.
	originalUser, originalSecond, originalHome := h.user, h.second, h.home
	h.stop()
	h.instant = false
	home, e := os.MkdirTemp("", "chatkeeper-usability-member-")
	if e != nil {
		h.task("T9", func() (string, error) { return "", errors.New("cannot create member home") })
		return
	}
	defer os.RemoveAll(home)
	h.home = home
	h.user = originalSecond
	h.second = originalUser
	defer func() { h.stop(); h.home = originalHome; h.user = originalUser; h.second = originalSecond }()
	if e = h.start(); e != nil {
		h.task("T9", func() (string, error) { return "", errors.New("cannot start member install") })
		return
	}
	ready := h.task("T9", func() (string, error) { return h.setup(true) })
	if ready {
		h.fixture("finish-member-setup", h.finishSetup)
	}
	h.task("6.5-member", func() (string, error) {
		if !ready {
			return h.unavailable("member setup UI")
		}
		// Allowed thread contains only B and the bot. Then include A and require
		// that the whole mixed thread remains, with an explanation on the row.
		oldSecond := h.second
		h.second = h.user
		_, e := h.defaultThread(false)
		h.second = oldSecond
		if e != nil {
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
		if e = h.pause(150 * time.Second); e != nil {
			return "", e
		}
		if e = h.present(ref, true); e != nil {
			return "", e
		}
		text := strings.ToLower(h.text())
		if !strings.Contains(text, "kept in slack") || !strings.Contains(text, "other people") {
			return "", errors.New("mixed-author refusal reason absent")
		}
		return "member/bot-only thread deleted; mixed thread saved and left whole", nil
	})
}
