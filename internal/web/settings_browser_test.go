//go:build !noslack && !windows

package web

import (
	"context"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestBrowserSettingsFolderMove selects a folder without typing a path and
// verifies the visible result and persisted configuration at both widths.
func TestBrowserSettingsFolderMove(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1")
	}
	for _, width := range []int{1280, 390} {
		t.Run(stringWidth(width), func(t *testing.T) {
			f, _, _ := newRulesFixture(t)
			t.Setenv("HOME", f.home)
			target := filepath.Join(f.home, "Desktop", "Backups 日本語")
			if e := os.MkdirAll(target, 0700); e != nil {
				t.Fatal(e)
			}
			if e := os.MkdirAll(filepath.Join(f.home, "ChatKeeper"), 0700); e != nil {
				t.Fatal(e)
			}
			original := nativeFolderDialog
			nativeFolderDialog = nil
			defer func() { nativeFolderDialog = original }()
			server := httptest.NewServer(f.a)
			defer server.Close()
			alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.WindowSize(width, 1000))...)
			defer cancel()
			ctx, cancel := chromedp.NewContext(alloc)
			defer cancel()
			ctx, cancel = context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			run := func(actions ...chromedp.Action[chromedp.Void]) {
				t.Helper()
				if e := chromedp.Do(ctx, actions...); e != nil {
					t.Fatal(e)
				}
			}
			has := func(text string) chromedp.Action[chromedp.Void] {
				return chromedp.Poll[chromedp.Void]("document.body.innerText.includes(" + jsString(text) + ")")
			}
			click := func(text string) {
				t.Helper()
				clickCtx, stop := context.WithCancel(ctx)
				defer stop()
				loaded := make(chan struct{}, 1)
				if e := chromedp.Listen(clickCtx, func(event any) {
					if _, ok := event.(*cdppage.EventLoadEventFired); ok {
						select {
						case loaded <- struct{}{}:
						default:
						}
					}
				}); e != nil {
					t.Fatal(e)
				}
				run(browserEvaluate(`(()=>{const e=[...document.querySelectorAll('a,button')].find(e=>e.innerText.trim()===`+jsString(text)+`);if(!e)throw Error('missing control');e.click()})()`, new(any)))
				select {
				case <-loaded:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			run(chromedp.Navigate(f.a.LaunchURL(server.URL)), chromedp.Navigate(server.URL+"/settings/"), has("Change tokens"))
			var overflow bool
			run(browserEvaluate(`document.documentElement.scrollWidth>innerWidth+1`, &overflow))
			if overflow {
				t.Fatal("horizontal overflow")
			}
			if dir := os.Getenv("CHATKEEPER_SCREENSHOT_DIR"); dir != "" {
				var b []byte
				run(browserCapture(&b, chromedp.Screenshot(chromedp.CSS("main"))))
				if e := os.MkdirAll(dir, 0700); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(filepath.Join(dir, "settings-"+stringWidth(width)+".png"), b, 0600); e != nil {
					t.Fatal(e)
				}
			}
			click("Change folder…")
			run(has("Choose a folder"))
			click("Up one folder")
			run(has("Desktop"))
			click("Desktop")
			run(has("Backups 日本語"))
			click("Backups 日本語")
			run(has(target))
			click("Use this folder")
			run(has("free"))
			click("Move saved threads")
			run(has("was kept"))
			if got := f.workspace().Storage; got != target {
				t.Fatalf("folder = %q", got)
			}
		})
	}
}
func stringWidth(width int) string {
	if width == 390 {
		return "narrow"
	}
	return "desktop"
}
