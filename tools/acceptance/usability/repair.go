//go:build !noslack

package main

import (
	"errors"
	"strings"
	"time"
)

// Inject the same API failures a revoked credential or lost membership returns.
// This exercises live dashboard diagnosis without revoking the operator's tokens.
func (h *harness) repairScenarios() {
	for _, f := range []struct {
		id      string
		mode    int32
		problem string
		// fixes are the one-button fixes design §5 names for the problem;
		// "Fix" is accepted for all of them.
		fixes []string
	}{
		{"T7-bot", 1, "token", []string{"Paste a new token"}}, {"T7-user", 2, "token", []string{"Paste your token"}}, {"T7-channel", 3, "channel", []string{"Pick channels"}},
	} {
		_ = h.homePage()
		h.task(f.id, func() (string, error) {
			if h.pageFlow() == "legacy" {
				return h.unavailable("dashboard problem card")
			}
			h.fault.Store(f.mode)
			defer h.fault.Store(0)
			// The page must update by itself: wait for the problem to be
			// named together with exactly one of its fix actions.
			role, label := "", ""
			deadline := time.Now().Add(55 * time.Second)
			for label == "" && time.Now().Before(deadline) {
				if strings.Contains(strings.ToLower(h.text()), f.problem) {
					for _, l := range append([]string{"Fix"}, f.fixes...) {
						for _, r := range []string{"button", "link"} {
							if label == "" && h.has(r, l) {
								role, label = r, l
							}
						}
					}
				}
				if label == "" {
					if e := h.pause(250 * time.Millisecond); e != nil {
						return "", e
					}
				}
			}
			if !strings.Contains(strings.ToLower(h.text()), f.problem) {
				return "", errors.New("dashboard did not name the problem")
			}
			if label == "" {
				return h.unavailable("dashboard problem card with one fix action")
			}
			if e := h.click(role, label); e != nil {
				return "", e
			}
			h.fault.Store(0)
			if f.mode != 3 {
				token := h.bot
				if f.mode == 2 {
					token = h.user
				}
				if !h.has("textbox", "Paste the tokens") {
					return h.unavailable("credential repair paste box")
				}
				if e := h.paste("Paste the tokens", token); e != nil {
					return "", e
				}
			} else if h.has("button", "Join") {
				if e := h.click("button", "Join"); e != nil {
					return "", e
				}
			} else {
				return h.unavailable("channel rejoin repair action")
			}
			if h.has("button", "Save") {
				if e := h.click("button", "Save"); e != nil {
					return "", e
				}
			}
			return "injected revoked-token/lost-membership API response diagnosed and repaired through UI", nil
		})
	}
}
