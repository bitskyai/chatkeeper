//go:build !noslack

package main

import (
	"testing"
)

func TestBannedCopy(t *testing.T) {
	for _, text := range []string{"cleanup", "Approval required", "source", "C0123456789", "1795927339.378439", "channels:history", `{"ok":true}`, "HTTP 403", "403 Forbidden"} {
		if len(violations(text, true)) == 0 {
			t.Errorf("missed %q", text)
		}
	}
	if v := violations("YOUR CONVERSATIONS, PRESERVED · Saved ✓ · Deleted after 1 minute · 4 messages · 200 threads", true); len(v) != 0 {
		t.Fatal(v)
	}
	if v := violations("Source trigger workflow", false); len(v) != 0 {
		t.Fatal(v)
	}
	// "workflow" and "trigger" are the product's words now.
	if v := violations("Your workflow · the trigger emoji", true); len(v) != 0 {
		t.Fatal(v)
	}
}

// Rebuilt pages are also held to the redesign's list, with its one exception.
func TestRebuiltPageCopy(t *testing.T) {
	for _, text := range []string{"Socket Mode is off", "Paste the manifest", "Plugins", "polling every 2 minutes", "delete epoch"} {
		if len(rebuiltViolations(text)) != 1 {
			t.Errorf("%q: %v", text, rebuiltViolations(text))
		}
	}
	if v := rebuiltViolations("Open App Manifest and add these lines. Your workflow saves the thread."); len(v) != 0 {
		t.Fatal(v)
	}
	rebuiltPages["/fixture"] = true
	defer delete(rebuiltPages, "/fixture")
	if !rebuiltPage("/fixture") || !rebuiltPage("/fixture/") || rebuiltPage("/") {
		t.Fatal("rebuilt pages are named by route")
	}
}
func TestBudgets(t *testing.T) {
	r := result{ID: "T1", Seconds: 179, Clicks: 15, Pastes: 2, Screens: 3}
	if budget(r) != "" {
		t.Fatal(budget(r))
	}
	r.Typed = 1
	if budget(r) == "" {
		t.Fatal("typing must fail T1")
	}
	r = result{ID: "T4", Clicks: 2}
	if budget(r) == "" {
		t.Fatal("two-click keep must fail")
	}
}
func TestRedaction(t *testing.T) {
	got := redact("xoxb-synthetic-token xoxp-synthetic-member xapp-synthetic-app")
	if got != "[REDACTED] [REDACTED] [REDACTED]" {
		t.Fatal("token redaction failed")
	}
}
