//go:build !noslack && !windows

package web

import (
	"context"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestBrowserBuiltinWorkflow drives Settings > Workflow in headless Chrome at
// desktop and narrow widths. CHATKEEPER_SCREENSHOTS=1 saves screenshots to
// CHATKEEPER_SCREENSHOT_DIR (default docs/screenshots).
func TestBrowserBuiltinWorkflow(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 to run headless Chrome")
	}
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md, folder: "{channel}/{yyyy}-{mm}"}, notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 10}}`)
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("saved", stepIs(stepSave, statusDone))
	server := httptest.NewServer(f.a)
	defer server.Close()
	dir := os.Getenv("CHATKEEPER_SCREENSHOT_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "docs", "screenshots")
	}
	for _, size := range []struct {
		name string
		w, h int
	}{{"desktop", 1280, 900}, {"narrow", 390, 844}} {
		t.Run(size.name, func(t *testing.T) {
			alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.WindowSize(size.w, size.h))...)
			defer cancel()
			ctx, cancel := chromedp.NewContext(alloc)
			defer cancel()
			ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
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
			capture := func(name string) {
				t.Helper()
				if os.Getenv("CHATKEEPER_SCREENSHOTS") == "" {
					return
				}
				var b []byte
				run(browserCapture(&b, chromedp.Screenshot(chromedp.CSS("main"))))
				if e := os.MkdirAll(dir, 0o755); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(filepath.Join(dir, "workflow-"+size.name+"-"+name+".png"), b, 0o644); e != nil {
					t.Fatal(e)
				}
			}
			run(chromedp.Navigate(f.a.LaunchURL(server.URL)), chromedp.Poll[chromedp.Void](`document.querySelector('h1') !== null`))
			run(chromedp.Navigate(server.URL+"/settings/integrations?workspace=fixture"), has("Built-in workflow"), has("5 · Delete from Slack"), has("Recent runs"))
			// No horizontal scrolling at any width.
			var overflow bool
			run(browserEvaluate(`document.documentElement.scrollWidth > window.innerWidth + 1`, &overflow))
			if overflow {
				t.Error("settings page scrolls horizontally at", size.w)
			}
			capture("builtin")
			run(chromedp.Click(chromedp.CSS(`[data-help] .help-toggle[data-help-key="builtin.delete"]`)), has("To undo, remove"))
			capture("help")
			// Close the popover so it does not cover the mode controls at narrow widths.
			run(chromedp.KeyEvent(kb.Escape))
			save := func(mode, want string) {
				t.Helper()
				run(chromedp.Click(chromedp.CSS(`input[name=mode][value=` + mode + `]`)))
				if _, e := chromedp.RunResponse(ctx, chromedp.Click(chromedp.CSS(`button[value=save]`))); e != nil {
					t.Fatal(e)
				}
				run(has("Saved."), has(want))
			}
			save("builder", "Steps from apps")
			capture("builder")
			save("builtin", "1 · Trigger")
		})
	}
}

func jsString(s string) string {
	b := []byte{'"'}
	for _, r := range s {
		switch r {
		case '"', '\\':
			b = append(b, '\\', byte(r))
		default:
			b = append(b, string(r)...)
		}
	}
	return string(append(b, '"'))
}

// browserCapture retains an action result while composing a sequence of steps
// (this file is package web; the shared helper lives in package web_test).
func browserCapture[T any](dst *T, action chromedp.Action[T]) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		value, err := action(ctx, target)
		if err == nil {
			*dst = value
		}
		return err
	})
}

func browserEvaluate[T any](expr string, dst *T) chromedp.Action[chromedp.Void] {
	return browserCapture(dst, chromedp.Evaluate[T](expr))
}
