//go:build !noslack

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestBrowserEvidenceIsScoped(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 for Chrome")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><h1>Rules</h1>
 <article>old-thread Saved ✓ Deleted ✓ (4 messages)</article>
 <article>current-thread Saved ✓ Deleting in 1 minute</article>
 <label>Paste the tokens<textarea oninput="document.querySelector('[aria-live]').textContent='✓ ChatKeeper\'s token · Could not verify Your token'"></textarea></label>
 <div aria-live="polite">✓ ChatKeeper's token</div>`))
	}))
	defer server.Close()
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.Env("TMPDIR=/tmp"))...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	h := &harness{ctx: ctx, out: t.TempDir(), current: &result{ID: "scope"}, seenScreens: map[string]bool{}}
	if e := chromedp.Do(ctx, chromedp.Navigate(server.URL)); e != nil {
		t.Fatal(e)
	}
	ref := []message{{Text: "current-thread"}}
	if h.waitRow(ref, "Deleted", 200*time.Millisecond) == nil {
		t.Fatal("old row proved current deletion")
	}
	if e := h.waitRow(ref, "Saved", time.Second); e != nil {
		t.Fatal(e)
	}
	if h.paste("Paste the tokens", "xoxp-synthetic") == nil {
		t.Fatal("bot checkmark proved failed user token")
	}
}

// refreshWait is only long enough while pageRefresh matches Home.
func TestPageRefreshMatchesHome(t *testing.T) {
	page, e := os.ReadFile("../../../internal/web/templates/pages/home.html")
	if e != nil {
		t.Fatal(e)
	}
	want := fmt.Sprintf(`id="workspaces" hx-get="/" hx-trigger="every %ds"`, int(pageRefresh/time.Second))
	if !strings.Contains(string(page), want) {
		t.Fatalf("Home does not refresh every %s", pageRefresh)
	}
}

func TestCopyVocabularyIsLimitedToSimplePages(t *testing.T) {
	if !simpleCopyPage("/workflow/", "") || !simpleCopyPage("/setup/step", "") {
		t.Fatal("simple page not scanned")
	}
	if simpleCopyPage("/view/thread", "") {
		t.Fatal("saved content was classified as product copy")
	}
}

func TestSimpleFlowSignalFailsMissingControls(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 for Chrome")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html data-flow="simple"><body><h1>Connect</h1></body></html>`))
	}))
	defer server.Close()
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox)...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	h := &harness{ctx: ctx, out: t.TempDir(), current: &result{ID: "signal"}, seenScreens: map[string]bool{}}
	if e := chromedp.Do(ctx, chromedp.Navigate(server.URL)); e != nil {
		t.Fatal(e)
	}
	if e := h.snapshot("signal"); e != nil {
		t.Fatal(e)
	}
	if _, e := h.unavailable("step label and Rules link"); e == nil {
		t.Fatal("simple flow missing controls classified as unimplemented")
	}
}

// Activity is the only page exempt from the copy check, and only by its route.
func TestCopyExemptionIsLogsRouteOnly(t *testing.T) {
	for route, want := range map[string]bool{"/activity": true, "/activity/": true, "/": false, "/workflow": false, "/setup/step": false, "/settings/": false, "/activity/extra": false, "/workflow/activity": false} {
		if copyExempt(route) != want {
			t.Errorf("copyExempt(%q) = %v", route, !want)
		}
	}
}

// A page cannot declare its way out of a finding: whatever data-flow says,
// banned copy is a FAIL and a missing control is a FAIL. Only the Logs route
// is exempt from the copy check.
func TestDeclaredFlowCannotDowngradeFindings(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 for Chrome")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html data-flow="legacy"><body><h1>Rules</h1><p>Cleanup approval for CFIXTURE01</p></body></html>`))
	}))
	defer server.Close()
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox)...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	h := &harness{ctx: ctx, out: t.TempDir(), current: &result{ID: "signal"}, seenScreens: map[string]bool{}, newSurface: true, flowKnown: true}
	for _, c := range []struct {
		route string
		fails int
	}{{"/workflow", 1}, {"/activity", 0}} {
		h.report.Results = nil
		if e := chromedp.Do(ctx, chromedp.Navigate(server.URL+c.route)); e != nil {
			t.Fatal(e)
		}
		if e := h.snapshot("signal"); e != nil {
			t.Fatal(e)
		}
		if len(h.report.Results) != c.fails {
			t.Fatalf("%s: %+v", c.route, h.report.Results)
		}
		for _, r := range h.report.Results {
			if r.Status != "FAIL" || !strings.Contains(r.Detail, "cleanup") || !strings.Contains(r.Detail, "id") {
				t.Fatalf("%s: copy finding downgraded: %+v", c.route, r)
			}
		}
	}
	if detail, e := h.unavailable("Rules page"); e == nil {
		t.Fatalf("missing control downgraded: %q", detail)
	}
}

// Navigation must not cancel an in-flight rule save on a slower machine.
func TestBrowserDeleteFixtureWaitsForSave(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 for Chrome")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html data-flow="simple"><h1>Rules</h1><button role="switch" aria-label="Delete" aria-checked="true" onclick="setTimeout(()=>{window.name='saved';this.setAttribute('aria-checked','false')},700)">Delete</button>`))
	}))
	defer server.Close()
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.Env("TMPDIR=/tmp"))...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	h := &harness{ctx: ctx, base: server.URL, out: t.TempDir(), current: &result{ID: "save"}, seenScreens: map[string]bool{}}
	if err := h.deleteOn(false); err != nil {
		t.Fatal(err)
	}
	var saved string
	if err := h.eval(`window.name`, &saved); err != nil || saved != "saved" {
		t.Fatal("navigated before rule save completed", saved, err)
	}
}
