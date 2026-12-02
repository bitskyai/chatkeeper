//go:build !noslack && !windows

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestBrowserWorkflowSaveSwitch turns the Save step off and on in Chrome,
// on a desktop and a narrow window: the steps that need it turn off with
// it and can't be turned on, and the sentence says the workflow does
// nothing. With CHATKEEPER_E2E_ARTIFACTS set, screenshots are saved under
// workflow-save-switch/.
func TestBrowserWorkflowSaveSwitch(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 to run headless Chrome")
	}
	dir := ""
	if base := os.Getenv("CHATKEEPER_E2E_ARTIFACTS"); base != "" {
		dir = filepath.Join(base, "workflow-save-switch")
		if e := os.MkdirAll(dir, 0o755); e != nil {
			t.Fatal(e)
		}
	}
	for _, size := range []struct {
		name string
		w, h int
	}{{"desktop", 1280, 1000}, {"narrow", 390, 844}} {
		t.Run(size.name, func(t *testing.T) {
			f := newBuiltinFixtureWith(t, "{mode: builtin, save_file: {enabled: true, format: markdown}, notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 1, in_thread: true}}", func(f *builtinFixture) {
				ownerToken(t, f)
				f.trigger = "{reactions: [white_check_mark], match: any, who: owner, owners: [UOWNER]}"
				f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER], reactions: [white_check_mark]}}"
			})
			server := httptest.NewServer(f.a)
			defer server.Close()
			alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.WindowSize(size.w, size.h))...)
			defer cancel()
			ctx, cancel := chromedp.NewContext(alloc)
			defer cancel()
			ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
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
			is := func(what, expr string) {
				t.Helper()
				var ok bool
				if run(browserEvaluate(expr, &ok)); !ok {
					t.Fatal(what)
				}
			}
			shot := func(name string) {
				t.Helper()
				is("the page scrolls sideways at "+name, `document.documentElement.scrollWidth <= window.innerWidth + 1`)
				if dir == "" {
					return
				}
				var b []byte
				run(browserCapture(&b, chromedp.FullScreenshot(90)))
				if e := os.WriteFile(filepath.Join(dir, size.name+"-"+name+".jpg"), b, 0o644); e != nil {
					t.Fatal(e)
				}
			}
			const save = `document.querySelector('#rules input[type="checkbox"][name="save"]')`
			run(chromedp.Navigate(f.a.LaunchURL(server.URL)), chromedp.Poll[chromedp.Void](`document.querySelector('h1') !== null`))
			run(chromedp.Navigate(server.URL+"/workflow?workspace=fixture"), has("Starts when"), has("Delete needs Save on, so nothing is deleted without a saved copy."))
			is("Save starts on, with its own switch", save+`.checked && !`+save+`.disabled`)
			shot("save-on")

			// Off: the steps that need it go off with it, and say why.
			run(chromedp.Evaluate[chromedp.Void](save+`.click()`), has("Save is off, so this workflow does nothing now."), has("ChatKeeper does nothing: every step is off."), has("Paused · every step is off"))
			is("the switches that need Save are off and locked", `!`+save+`.checked && ['input[name="save_file"]', 'input[name="notify"]', '[data-step="delete"]'].every(s => { const e = document.querySelector('#rules ' + s); return e.disabled && !e.checked && e.getAttribute('aria-checked') !== 'true'; })`)
			if ws := f.workspace(); stepsOf(ws) != [4]bool{} || ws.Cleanup.Enabled {
				t.Fatalf("saved %v", stepsOf(ws))
			}
			shot("save-off")

			// On again: only Save; the others wait to be turned on.
			run(chromedp.Evaluate[chromedp.Void](save+`.click()`), has("Save is on. The other steps stay off until you turn them on."), has("ChatKeeper saves the whole thread"))
			is("the other switches can be used again", `['input[name="save_file"]', 'input[name="notify"]', '[data-step="delete"]'].every(s => !document.querySelector('#rules ' + s).disabled)`)
			if ws := f.workspace(); stepsOf(ws) != [4]bool{true, false, false, false} {
				t.Fatalf("saved %v", stepsOf(ws))
			}
			// The thread file, by its own switch.
			run(chromedp.Evaluate[chromedp.Void](`document.querySelector('#rules input[name="save_file"]').click()`), chromedp.Poll[chromedp.Void](`document.querySelector('#rules input[name="save_file"]').checked && document.body.innerText.includes("Saved.")`))
			if ws := f.workspace(); stepsOf(ws) != [4]bool{true, true, false, false} {
				t.Fatalf("saved %v", stepsOf(ws))
			}
			// Mark has the same switch: on ticks the saved mark, off clears both marks.
			const mark = `document.querySelector('#rules input[data-step="mark"]')`
			run(chromedp.Evaluate[chromedp.Void](mark+`.click()`), chromedp.Poll[chromedp.Void](mark+`.checked && document.querySelector('#rules input[name="notify"]').checked && !document.querySelector('#rules section[aria-labelledby="wf-mark"]').classList.contains('wf-off')`))
			if ws := f.workspace(); stepsOf(ws) != [4]bool{true, true, true, false} {
				t.Fatalf("saved %v", stepsOf(ws))
			}
			run(chromedp.Evaluate[chromedp.Void](`document.querySelector('#rules input[name="marker"]').click()`), chromedp.Poll[chromedp.Void](`document.querySelector('#rules input[name="marker"]').checked`))
			run(chromedp.Evaluate[chromedp.Void](mark+`.click()`), chromedp.Poll[chromedp.Void](`!`+mark+`.checked && !document.querySelector('#rules input[name="notify"]').checked && !document.querySelector('#rules input[name="marker"]').checked && document.querySelector('#rules section[aria-labelledby="wf-mark"]').classList.contains('wf-off')`))
			if ws := f.workspace(); stepsOf(ws) != [4]bool{true, true, false, false} || ws.Workflow.Delete.Marker != "" {
				t.Fatalf("saved %v, waiting mark %q", stepsOf(ws), ws.Workflow.Delete.Marker)
			}
			// Delete, from the keyboard: Space asks first and the switch stays off until Continue.
			const del = `document.querySelector('#rules input[data-step="delete"]')`
			run(chromedp.Focus(chromedp.CSS(`#rules input[data-step="delete"]`)), chromedp.KeyEvent(" "), has("ChatKeeper saves each thread you mark, then deletes it from Slack"))
			is("Delete stays off while it asks", `!`+del+`.checked && document.activeElement === `+del)
			if ws := f.workspace(); ws.Workflow.Delete.Enabled {
				t.Fatal("Delete turned on before the consent")
			}
			shot("asks-before-delete")
			run(chromedp.Click(chromedp.CSS(`[data-consent-continue]`)), chromedp.Poll[chromedp.Void](del+` && `+del+`.checked`))
			is("every step header has the same switch", `[...document.querySelectorAll('#rules .wf-card-head')].slice(1).every(h => h.querySelectorAll('label.step-switch > input[type="checkbox"][role="switch"]').length === 1)`)
			shot("all-switches")
		})
	}
}
