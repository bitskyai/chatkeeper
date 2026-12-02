//go:build !noslack && !windows

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// TestBrowserRulesAndDashboard drives the dashboard (status word, the rule
// sentence, recent rows as sentences) and the Rules page (inline controls,
// delete toggle with consent), on a desktop and a narrow window. With
// CHATKEEPER_E2E_ARTIFACTS set, screenshots are saved under rules-dashboard/.
func TestBrowserRulesAndDashboard(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 to run headless Chrome")
	}
	f := newBuiltinFixtureWith(t, "{mode: builtin, save_file: {enabled: true, format: markdown}, notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 10, in_thread: true}}", func(f *builtinFixture) {
		ownerToken(t, f)
		f.trigger = "{reactions: [white_check_mark], match: any, who: owner, owners: [UOWNER]}"
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER], reactions: [white_check_mark]}}"
	})
	f.arm()
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	server := httptest.NewServer(f.a)
	defer server.Close()
	dir := ""
	if base := os.Getenv("CHATKEEPER_E2E_ARTIFACTS"); base != "" {
		dir = filepath.Join(base, "rules-dashboard")
		if e := os.MkdirAll(dir, 0o755); e != nil {
			t.Fatal(e)
		}
	}
	for _, size := range []struct {
		name string
		w, h int
	}{{"desktop", 1280, 1000}, {"narrow", 390, 844}} {
		t.Run(size.name, func(t *testing.T) {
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
			text := func() string {
				var s string
				run(browserEvaluate(`document.body.innerText`, &s))
				return s
			}
			capture := func(name string) {
				t.Helper()
				if dir == "" {
					return
				}
				var b []byte
				run(browserCapture(&b, chromedp.FullScreenshot(90)))
				if e := os.WriteFile(filepath.Join(dir, size.name+"-"+name+".png"), b, 0o644); e != nil {
					t.Fatal(e)
				}
			}
			noOverflow := func(where string) {
				t.Helper()
				var overflow bool
				run(browserEvaluate(`document.documentElement.scrollWidth > window.innerWidth + 1`, &overflow))
				if overflow {
					t.Error(where, "scrolls horizontally at", size.w)
				}
			}
			clean := func(where string) {
				t.Helper()
				list := banned
				if where == "rules" {
					list = rebuiltBanned
				}
				if m := list.FindString(offNav(text())); m != "" {
					t.Errorf("%s shows %q", where, m)
				}
			}
			run(chromedp.Navigate(f.a.LaunchURL(server.URL)), chromedp.Poll[chromedp.Void](`document.querySelector('h1') !== null`))

			// Dashboard: one glance.
			run(chromedp.Navigate(server.URL+"/"), has("Working · instant"), has("Edit rule"), has("“Release notes”"), has("Saved ✓"))
			body := text()
			wants := []string{"When you", "react with ✅", "in #fixture", "ChatKeeper saves the whole thread to", "and deletes it from Slack after 10 minutes", "Saved ✓", "File ✓", "Open saved copy", "Home\nWorkflow\nSaved threads\nActivity\nSettings"}
			if size.name == "desktop" {
				// The first pass sees the pending delete; it then turns
				// delete off and on, which keeps that thread.
				wants = append(wants, "Deleting in", "Keep in Slack")
			}
			for _, want := range wants {
				if !strings.Contains(body, want) {
					t.Errorf("dashboard misses %q", want)
				}
			}
			for _, gone := range []string{"Check now", "Technical log", "Recent runs"} {
				if strings.Contains(body, gone) {
					t.Errorf("dashboard still shows %q", gone)
				}
			}
			clean("dashboard")
			noOverflow("dashboard")
			capture("dashboard")

			// Rules from Edit rule.
			var edit string
			run(browserEvaluate(`[...document.querySelectorAll('a')].find(a => a.innerText.trim() === 'Edit rule').getAttribute('href')`, &edit))
			if edit != "/workflow?workspace=fixture" {
				t.Fatalf("Edit rule goes to %q", edit)
			}
			run(chromedp.Navigate(server.URL+edit), chromedp.Poll[chromedp.Void](`document.querySelector('h1')?.innerText === 'Workflow'`), has("Starts when"), has("Make a thread file"))
			clean("rules")
			noOverflow("rules")
			capture("rules")
			run(chromedp.Click(chromedp.CSS(`details[data-pop=who] > summary`)), has("You and these people"), has("Anyone"))
			capture("rules-who")
			run(chromedp.Click(chromedp.CSS(`details[data-pop=who] > summary`)), chromedp.Click(chromedp.CSS(`details[data-pop=channels] > summary`)), has("All channels ChatKeeper is in"), has("#fixture-other"), has("ChatKeeper joins it"))
			capture("rules-channels")
			run(chromedp.Click(chromedp.CSS(`details[data-pop=channels] > summary`)))
			// The emoji picker opens from its button, lists emoji and stays on screen.
			const openPicker = `document.querySelector('.ep-pop:not([hidden]) .ep-item') !== null`
			run(chromedp.Click(chromedp.CSS(`[data-emoji-picker]:has(input[name=reaction]) [data-ep-open]`)), chromedp.Poll[chromedp.Void](openPicker))
			var box struct{ Width, Left, Right float64 }
			run(browserEvaluate(`(() => { const r = document.querySelector('.ep-pop:not([hidden])').getBoundingClientRect(); return {width: r.width, left: r.left, right: r.right - innerWidth} })()`, &box))
			if box.Width > 400 || box.Left < 0 || box.Right > 0 {
				t.Errorf("emoji picker: %+v", box)
			}
			noOverflow("rules-emoji")
			capture("rules-emoji")
			var closed bool
			run(chromedp.KeyEvent(kb.Escape), chromedp.Poll[chromedp.Void](`document.querySelector('.ep-pop:not([hidden])') === null`), browserEvaluate(`true`, &closed))
			// Delete off at once; on only after the consent.
			run(chromedp.Click(chromedp.CSS(`[data-step="delete"]`)), has("and leaves it in Slack."), has("Saved."))
			if ws := f.workspace(); ws.Workflow.Delete.Enabled {
				t.Error("toggle did not turn delete off")
			}
			run(chromedp.Click(chromedp.CSS(`[data-step="delete"]`)), has("ChatKeeper saves each thread you mark, then deletes it from Slack after 10 minutes."))
			noOverflow("consent")
			capture("rules-consent")
			run(chromedp.Click(chromedp.CSS(`[data-consent-continue]`)), has("Delete is on."), has("and deletes it from Slack after"))
			if ws := f.workspace(); !deleteOn(ws) {
				t.Error("consent did not turn delete on")
			}
			run(chromedp.Click(chromedp.CSS(`details[data-pop=more] > summary`)), has("Subfolder for thread files"))
			// The waiting emoji (T12): tick the mark, open its picker, choose 👀.
			const waiting = `[data-emoji-picker]:has(input[name=marker_reaction]) [data-ep-open]`
			var ticked bool
			run(browserEvaluate(`(() => { const m = document.querySelector('input[name=marker]'); if (!m.checked) m.click(); return true })()`, &ticked), chromedp.Poll[chromedp.Void](`document.querySelector('`+waiting+`') !== null`))
			var named int
			run(browserEvaluate(`document.querySelectorAll('[data-ep-open][aria-label^="Waiting emoji: "]').length`, &named))
			if named != 1 {
				t.Fatalf("%d buttons are named Waiting emoji", named)
			}
			run(chromedp.Click(chromedp.CSS(waiting)), chromedp.Poll[chromedp.Void](`document.querySelector('.ep-pop:not([hidden]) .ep-item[data-name=eyes]') !== null`),
				browserEvaluate(`(() => { document.querySelector('.ep-pop:not([hidden]) .ep-item[data-name=eyes]').click(); return true })()`, &ticked),
				chromedp.Poll[chromedp.Void](`document.querySelector('input[name=marker_reaction]')?.value === 'eyes'`))
			for i := 0; i < 100 && f.workspace().Workflow.Delete.Marker != "eyes"; i++ {
				time.Sleep(50 * time.Millisecond)
			}
			if got := f.workspace().Workflow.Delete.Marker; got != "eyes" {
				t.Errorf("waiting emoji saved as %q", got)
			}
			noOverflow("rules-status-emoji")
			capture("rules-status-emoji")
			capture("rules-more")

			// Logs holds the technical parts.
			run(chromedp.Navigate(server.URL+"/activity"), has("Check now"), has("Technical log"))
		})
	}
}
