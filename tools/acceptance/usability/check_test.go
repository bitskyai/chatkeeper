//go:build !noslack

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBannedCopy(t *testing.T) {
	for _, text := range []string{"cleanup", "Approval required", "workflow", "source", "trigger", "C0123456789", "1795927339.378439", "channels:history", `{"ok":true}`, "HTTP 403", "403 Forbidden"} {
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
}

// "Workflow" is the name of a page: a simple page may show it as the
// navigation's link and, until the redesign rebuilds that page, nowhere
// else. A rebuilt page uses "workflow" and "trigger" as its own words and
// is held to the redesign's list instead.
func TestWorkflowIsAllowedOnlyAsThePageOrOnRebuiltPages(t *testing.T) {
	const nav = "Home\nWorkflow\nSaved threads\nActivity\nSettings\nSign out\n"
	for _, route := range []string{"/", "/workflow", "/workflow/", "/setup/step"} {
		if rebuiltPage(route) {
			// Its pull request rebuilt it; the list below is not its list.
			continue
		}
		if v := pageViolations(route, nav+"Rules\nWhen you react, ChatKeeper saves the whole thread."); len(v) != 0 {
			t.Errorf("%s: the navigation alone gave %v", route, v)
		}
		for _, text := range []string{"Your workflow", "Open Workflow steps", "the trigger emoji", "Workflow\nSaved threads", "cleanup", "C0123456789"} {
			if len(pageViolations(route, nav+text)) == 0 {
				t.Errorf("%s: missed %q outside the navigation", route, text)
			}
		}
	}
	if v := pageViolations("/settings/", nav+"Workflow Builder trigger"); len(v) != 0 {
		t.Errorf("a page that is not simple: %v", v)
	}
	rebuiltPages["/fixture"], rebuiltPages["/setup/step"] = true, true
	defer delete(rebuiltPages, "/fixture")
	defer delete(rebuiltPages, "/setup/step")
	if v := pageViolations("/setup/step", nav+"Your workflow · the trigger emoji"); len(v) != 0 {
		t.Errorf("a rebuilt page: %v", v)
	}
	for _, text := range []string{"cleanup", "Approval required", "source", "C0123456789", "Socket Mode is off", "polling every 2 minutes"} {
		if len(pageViolations("/setup/step", nav+text)) == 0 {
			t.Errorf("a rebuilt simple page: missed %q", text)
		}
	}
	if len(pageViolations("/fixture", nav+"Paste the manifest")) != 1 {
		t.Error("a rebuilt page is held to the redesign's list")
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
	if !rebuiltPage("/fixture") || !rebuiltPage("/fixture/") || rebuiltPage("/elsewhere") {
		t.Fatal("rebuilt pages are named by route")
	}
	// Setup is one flow under one address: all of its screens or none.
	if !rebuiltPage("/setup/") || !rebuiltPage("/setup/step") || !rebuiltPage("/setup/post-test") || rebuiltPage("/setup-other") {
		t.Fatal("the setup screens are rebuilt together")
	}
	if v := pageViolations("/setup/step", "Workflow Builder steps need the App-Level Token."); len(v) != 0 {
		t.Fatal("what works here on Connect:", v)
	}
	if len(pageViolations("/setup/step", "polling every 2 minutes")) == 0 || len(pageViolations("/setup/step", "cleanup token")) == 0 {
		t.Fatal("setup screens are held to the redesign's list and the old words")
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

func TestTally(t *testing.T) {
	r := report{Results: []result{{ID: "T1", Status: "PASS"}, {ID: "T22", Status: deferred, Detail: "gate not run"}}}
	got := r.tally()
	if got.fails(true) || got.fails(false) {
		t.Fatal("a deferral must not fail a run")
	}
	if want := "0 failed, 0 NOT YET IMPLEMENTED, 1 DEFERRED (T22: gate not run)"; got.String() != want {
		t.Fatalf("summary %q, want %q", got, want)
	}
	dir := t.TempDir()
	if e := r.write(dir); e != nil {
		t.Fatal(e)
	}
	md, e := os.ReadFile(filepath.Join(dir, "report.md"))
	if e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{"Summary: " + got.String(), "|T22|DEFERRED|"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("report.md lacks %q", want)
		}
	}

	r.Results = append(r.Results, result{ID: "T2", Status: missing})
	if got = r.tally(); got.incomplete != 1 || !got.fails(true) || got.fails(false) {
		t.Fatalf("missing work fails a strict run only: %+v", got)
	}
	r.Results = append(r.Results, result{ID: "T3", Status: "FAIL"})
	if got = r.tally(); got.failed != 1 || len(got.deferrals) != 1 || !got.fails(false) {
		t.Fatalf("a failure always fails: %+v", got)
	}
}
