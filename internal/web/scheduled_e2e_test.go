//go:build !noslack && !windows

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/cleanup"
	"github.com/chromedp/chromedp"
)

// browserSession opens headless Chrome signed in to the app.
func browserSession(t *testing.T, a *App, url string, w, h int) (run func(...chromedp.Action[chromedp.Void]), has func(string) chromedp.Action[chromedp.Void]) {
	t.Helper()
	alloc, cancelAlloc := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.WindowSize(w, h))...)
	ctx, cancelCtx := chromedp.NewContext(alloc)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	t.Cleanup(func() { cancel(); cancelCtx(); cancelAlloc() })
	run = func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if e := chromedp.Do(ctx, actions...); e != nil {
			t.Fatal(e)
		}
	}
	has = func(text string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void]("document.body.innerText.includes(" + jsString(text) + ")")
	}
	run(chromedp.Navigate(a.LaunchURL(url)), chromedp.Poll[chromedp.Void](`document.querySelector('h1') !== null`))
	return run, has
}

// TestBrowserScheduledDeletes: a failed scheduled run is a dashboard problem
// with one button; the run that works replaces it with the thread's result
// while the page is open; a thread the schedule could not delete leads to
// its reason on Logs. With CHATKEEPER_E2E_ARTIFACTS set, screenshots are
// saved under scheduled-deletes/.
func TestBrowserScheduledDeletes(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 to run headless Chrome")
	}
	f := newScheduleFixture(t)
	server := httptest.NewServer(f.a)
	defer server.Close()
	run, has := browserSession(t, f.a, server.URL, 390, 844)
	capture := func(name string) {
		t.Helper()
		base := os.Getenv("CHATKEEPER_E2E_ARTIFACTS")
		if base == "" {
			return
		}
		dir := filepath.Join(base, "scheduled-deletes")
		if e := os.MkdirAll(dir, 0o755); e != nil {
			t.Fatal(e)
		}
		var b []byte
		run(browserCapture(&b, chromedp.FullScreenshot(90)))
		if e := os.WriteFile(filepath.Join(dir, name+".png"), b, 0o644); e != nil {
			t.Fatal(e)
		}
	}
	noOverflow := func(where string) {
		t.Helper()
		var overflow bool
		run(browserEvaluate(`document.documentElement.scrollWidth > window.innerWidth + 1`, &overflow))
		if overflow {
			t.Error(where, "scrolls horizontally")
		}
	}
	// follow goes where the link says, as a click would.
	follow := func(selector, want string) {
		t.Helper()
		var href string
		run(browserEvaluate(`document.querySelector(`+jsString(selector)+`).getAttribute('href')`, &href))
		if href != want {
			t.Fatalf("%s goes to %q, want %q", selector, href, want)
		}
		run(chromedp.Navigate(server.URL + href))
	}

	t.Setenv("WORKFLOW_DELETE_TOKEN", "")
	f.a.runScheduledCleanup(f.a.ctx, time.Now().Add(3*time.Hour))
	run(chromedp.Navigate(server.URL+"/"), has("The scheduled delete couldn't run: ChatKeeper has no working token to delete with."), has("Needs attention"))
	// One fix button on the card.
	var n int
	run(browserEvaluate(`document.querySelector('.problem').querySelectorAll('.problem-fix a, .problem-fix button').length`, &n))
	if n != 1 {
		t.Error("the scheduled problem offers", n, "fixes")
	}
	var fix string
	run(browserEvaluate(`document.querySelector('.problem .problem-fix a').innerText.trim()`, &fix))
	if fix != "Paste your token" {
		t.Errorf("fix is %q", fix)
	}
	noOverflow("dashboard with the problem")
	capture("dashboard-failed")

	// The page stays open; the next run works.
	t.Setenv("WORKFLOW_DELETE_TOKEN", "xoxb-synthetic")
	f.a.runScheduledCleanup(f.a.ctx, time.Now().Add(6*time.Hour))
	run(has("Deleted ✓ (1 message) · by schedule"), chromedp.Poll[chromedp.Void](`!document.body.innerText.includes("scheduled delete couldn't")`))
	noOverflow("dashboard with the result")
	capture("dashboard-deleted")
	run(chromedp.Navigate(server.URL+"/workflow?workspace=fixture"), has("Deleted ✓ (1 message) · by schedule"))

	// A thread the schedule could not delete: the card leads to the reason.
	scheduledRunOf(t, f, time.Now(), "refused", "cleanup API refused; pending retained", cleanup.Result{TS: builtinKey.RootTS, Status: "refused"})
	run(chromedp.Navigate(server.URL+"/"), has("The scheduled delete couldn't delete 1 thread."), has("Not deleted ✗ Slack refused · by schedule"))
	capture("dashboard-thread-failed")
	follow(`.problem .problem-fix a`, "/activity#scheduled-fixture")
	run(has("Scheduled deletes"), has("cleanup API refused; pending retained"), has("1 failed"))
	var hash string
	var inView bool
	// Browser anchor scrolling rounds to device pixels; allow the same
	// one-pixel tolerance as the overflow check when the header height changes.
	run(browserEvaluate(`location.pathname + location.hash`, &hash), browserEvaluate(`(() => { const r = document.getElementById('scheduled-fixture').getBoundingClientRect(); return r.top >= -1 && r.top < window.innerHeight })()`, &inView))
	if hash != "/activity#scheduled-fixture" || !inView {
		t.Error("See details did not land on the scheduled runs", hash, inView)
	}
	noOverflow("logs")
	capture("logs-scheduled")
}

// TestBrowserStepsDeleteToggle: Integrations says the delete step is off and
// links to Rules, where the Delete switch turns it on after the consent,
// keeping the workspace's steps.
func TestBrowserStepsDeleteToggle(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 to run headless Chrome")
	}
	f := newStepsDeleteOffFixture(t)
	server := httptest.NewServer(f.a)
	defer server.Close()
	run, has := browserSession(t, f.a, server.URL, 1280, 1000)
	run(chromedp.Navigate(server.URL+"/settings/integrations?workspace=fixture"), has("The delete step is off, so it deletes nothing."))
	var href string
	run(browserEvaluate(`document.querySelector('.delete-step a').getAttribute('href')`, &href))
	if href != "/workflow?workspace=fixture" {
		t.Fatalf("Integrations links to %q", href)
	}
	run(chromedp.Navigate(server.URL+href), chromedp.Poll[chromedp.Void](`document.querySelector('h1')?.innerText === 'Workflow'`), has("and leaves it in Slack."))
	run(chromedp.Click(chromedp.CSS(`[data-step="delete"]`)), has("The delete step in your Slack workflows will delete a saved thread from Slack each time it runs and you confirm it there."))
	entry, _ := f.a.Manager.Entry("fixture")
	if entry.Workspace.Cleanup.Enabled {
		t.Fatal("delete turned on before the consent")
	}
	run(chromedp.Click(chromedp.CSS(`[data-consent-continue]`)), has("Delete is on. The delete step in your Slack workflows now deletes a thread after you confirm it there."))
	entry, _ = f.a.Manager.Entry("fixture")
	if ws := entry.Workspace; !ws.Cleanup.Enabled || !builderSteps(ws) {
		t.Fatal("the switch did not turn the delete step on, or left the steps", ws.Cleanup, ws.Workflow.Mode)
	}
	run(chromedp.Navigate(server.URL+"/settings/integrations?workspace=fixture"), has("The delete step is on"), has("Turn Delete off in Workflow"))
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("turning Delete on deleted something")
	}
}
