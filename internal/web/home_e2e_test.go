//go:build !noslack && !windows

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestBrowserHome drives Home in a browser: What works answers why the
// automation steps are unavailable on a Free plan and stays open while Home
// refreshes itself around it; a slow-down shows as one calm line and goes
// away by itself. With CHATKEEPER_E2E_ARTIFACTS set, screenshots are saved
// under home/.
func TestBrowserHome(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 to run headless Chrome")
	}
	f, do, _ := newRulesFixture(t)
	f.fake.Overrides["team.billing.info"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":true,"plan":"free"}`) }
	f.a.forgetDirectory("fixture")
	server := httptest.NewServer(f.a)
	defer server.Close()
	dir := ""
	if base := os.Getenv("CHATKEEPER_E2E_ARTIFACTS"); base != "" {
		dir = filepath.Join(base, "home")
		if e := os.MkdirAll(dir, 0o755); e != nil {
			t.Fatal(e)
		}
	}
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.WindowSize(1280, 900))...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 120*time.Second)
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
	gone := func(text string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void]("!document.body.innerText.includes(" + jsString(text) + ")")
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
		if e := os.WriteFile(filepath.Join(dir, name+".png"), b, 0o644); e != nil {
			t.Fatal(e)
		}
	}
	run(chromedp.Navigate(f.a.LaunchURL(server.URL)), chromedp.Poll[chromedp.Void](`document.querySelector('h1') !== null`))
	run(chromedp.Navigate(server.URL+"/"), has("Working · instant"), has("What works here"))
	if strings.Contains(text(), "paid Slack plan") {
		t.Fatal("the closed list is read out")
	}
	capture("1-home")

	// One click answers the question; the list fills in by itself.
	run(chromedp.Click(`#works-fixture summary`), has("Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job."), has("Your Slack plan: Free"))
	capture("2-what-works-free-plan")

	// Home swaps itself every five seconds; the opened list stays open.
	var marked bool
	run(browserEvaluate(`(()=>{document.querySelector('#workspace-fixture .ws-head').dataset.seen='1';return true})()`, &marked))
	run(chromedp.Poll[chromedp.Void](`!document.querySelector('#workspace-fixture .ws-head').dataset.seen`))
	var open bool
	run(browserEvaluate(`document.querySelector('#works-fixture').open && document.body.innerText.includes('need a paid Slack plan')`, &open))
	if !open {
		t.Fatal("Home's refresh closed the list")
	}

	// A slow-down: one calm line with the time, then nothing.
	f.fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(429)
	}
	if r := do("POST", "/api/facts/refresh", url.Values{"workspace": {"fixture"}, "kind": {"people"}}); r.StatusCode != 502 {
		t.Fatalf("refresh during a slow-down: %d", r.StatusCode)
	}
	run(has("Slack asked ChatKeeper to slow down. It will continue at"), has("Nothing is lost; marked threads are saved as soon as it resumes."), has("Slowed down by Slack · continues"))
	capture("3-slowed-down")
	run(gone("asked ChatKeeper to slow down"), has("Working · instant"))
	if !strings.Contains(text(), "need a paid Slack plan") {
		t.Fatal("the list closed while Home changed around it")
	}
}
