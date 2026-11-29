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
	}{
		{"T7-bot", 1, "token"}, {"T7-user", 2, "token"}, {"T7-channel", 3, "channel"},
	} {
		_ = h.homePage()
		h.task(f.id, func() (string, error) {
			if h.pageFlow() == "legacy" {
				return h.unavailable("dashboard problem card")
			}
			h.fault.Store(f.mode)
			defer h.fault.Store(0)
			if e := h.waitText(f.problem, 55*time.Second); e != nil {
				return "", e
			}
			// Error details must be visible, not a raw API code or just a red icon.
			if !strings.Contains(strings.ToLower(h.text()), f.problem) {
				return "", errors.New("dashboard did not name the problem")
			}
			role := "button"
			label := "Fix"
			if !h.has(role, label) {
				role = "link"
			}
			if !h.has(role, label) {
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
