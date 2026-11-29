//go:build !noslack

package main

import (
	"context"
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

func TestCopyVocabularyIsLimitedToSimplePages(t *testing.T) {
	if !simpleCopyPage("/rules/", "") || !simpleCopyPage("/setup/step", "") {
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

// After the simple flow has appeared, a page that still declares the legacy
// flow (Rules page and dashboard before PR 4/PR 5) is incomplete, never a pass
// and never silently accepted: it is reported NOT YET IMPLEMENTED by name.
func TestLegacySurfaceIsReportedNotYetImplemented(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 for Chrome")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html data-flow="legacy"><body><h1>Dashboard</h1></body></html>`))
	}))
	defer server.Close()
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox)...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	h := &harness{ctx: ctx, out: t.TempDir(), current: &result{ID: "signal"}, seenScreens: map[string]bool{}, newSurface: true, flowKnown: true}
	if e := chromedp.Do(ctx, chromedp.Navigate(server.URL)); e != nil {
		t.Fatal(e)
	}
	detail, e := h.unavailable("Rules page")
	if e != nil || !strings.HasPrefix(detail, missing) || !strings.Contains(detail, `"Dashboard"`) {
		t.Fatalf("legacy surface: %q %v", detail, e)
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
