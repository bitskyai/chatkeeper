//go:build !noslack

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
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
	if !simpleCopyPage("Rules", "") || !simpleCopyPage("Connect", "Connection setup · Step 1") {
		t.Fatal("simple page not scanned")
	}
	if simpleCopyPage("A saved thread about workflow approvals", "") {
		t.Fatal("saved content was classified as product copy")
	}
}
