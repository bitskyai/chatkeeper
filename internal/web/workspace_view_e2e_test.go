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
)

// TestBrowserWorkspaceView drives the pipeline workspace card (Settings and
// Dashboard), the background Check now panel and the Workflow page's channel
// picker and Recent runs. With CHATKEEPER_E2E_ARTIFACTS set, screenshots are
// saved under workspace-view/ there.
func TestBrowserWorkspaceView(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 to run headless Chrome")
	}
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md, folder: "{channel}/{yyyy}-{mm}"}, notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: false, undo_minutes: 10}}`)
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("notified", stepIs(stepNotify, statusDone))
	server := httptest.NewServer(f.a)
	defer server.Close()
	dir := ""
	if base := os.Getenv("CHATKEEPER_E2E_ARTIFACTS"); base != "" {
		dir = filepath.Join(base, "workspace-view")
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
			capture := func(name, selector string) {
				t.Helper()
				if dir == "" {
					return
				}
				var b []byte
				run(browserCapture(&b, chromedp.Screenshot(chromedp.CSS(selector))))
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
			run(chromedp.Navigate(f.a.LaunchURL(server.URL)), chromedp.Poll[chromedp.Void](`document.querySelector('h1') !== null`))

			// Settings card follows the pipeline.
			run(chromedp.Navigate(server.URL+"/settings/"), has("Workflow"), has("Edit workflow"), has("Recent runs"), has("#fixture · Release notes"))
			body := text()
			for _, want := range []string{"Trigger", ":white_check_mark:", "Archive", "Save thread file", "On · markdown", "Notify", "react :inbox_tray:", "Delete from Slack", "Off", "Archive · done", "Save · done", "Notify · done", "Delete · skipped", "Live events connected · backup check every 2 minutes", "Technical log"} {
				if !strings.Contains(body, want) {
					t.Errorf("settings card misses %q", want)
				}
			}
			for _, bad := range []string{"CFIXTURE / ", "2m0s", "(@)", "archived or updated", "1 channels"} {
				if strings.Contains(body, bad) {
					t.Errorf("settings card shows %q", bad)
				}
			}
			var logOpen bool
			run(browserEvaluate(`document.querySelector('details.techlog').open`, &logOpen))
			if logOpen {
				t.Error("technical log should start collapsed")
			}
			noOverflow("settings")
			capture("settings-card", "#workspace-fixture")

			// Check now runs in the background and the panel refreshes itself.
			run(chromedp.Evaluate[chromedp.Void](`window.checkSwaps = 0; document.addEventListener('htmx:afterSwap', e => { if (e.detail.target.id === 'check-fixture') window.checkSwaps++; });`),
				chromedp.Click(chromedp.CSS(`#workspace-fixture form[action="/settings/check"] button`)),
				chromedp.Poll[chromedp.Void](`window.checkSwaps > 0 && !document.querySelector('#check-fixture .running') && document.querySelector('#check-fixture').innerText.includes('Check now results')`), has("What this means"), has("How capture works now"))
			body = text()
			if strings.Contains(body, "still running") {
				t.Error("check panel stayed stale")
			}
			if !strings.Contains(body, "#fixture · app is a member · ") {
				t.Error("check panel lacks the channel step", body)
			}
			capture("check-now", "main")

			// Dashboard shows the same card.
			run(chromedp.Navigate(server.URL+"/"), has("Recent runs"), has("#fixture · Release notes"))
			noOverflow("dashboard")
			capture("dashboard", "main")

			// Workflow page: channel picker by name, owners without "(@)", runs readable.
			run(chromedp.Navigate(server.URL+"/settings/workflow?workspace=fixture"), has("All channels the app is in"), has("#fixture-other"), has("invite the app first"), has("Recent runs"))
			body = text()
			for _, bad := range []string{"(@)", "CFIXTURE /", "1000000000.000001", "list channel ids"} {
				if strings.Contains(body, bad) {
					t.Errorf("workflow page shows %q", bad)
				}
			}
			var broken int
			run(browserEvaluate(`[...document.querySelectorAll('img[data-emoji]')].filter(i => i.complete && i.naturalWidth === 0).length`, &broken))
			if broken > 0 {
				t.Errorf("%d broken emoji images", broken)
			}
			noOverflow("workflow")
			capture("workflow-channels", ".channel-picker")
			capture("workflow-runs", "table.runs")

			// Choosing one channel by name saves its id.
			run(chromedp.Click(chromedp.CSS(`input[name=channel_mode][value=list]`)))
			var checked bool
			run(browserEvaluate(`document.querySelector('input[name=channels][value=CFIXTURE]').checked`, &checked))
			if !checked {
				run(chromedp.Click(chromedp.CSS(`input[name=channels][value=CFIXTURE]`)))
			}
			if _, e := chromedp.RunResponse(ctx, chromedp.Click(chromedp.CSS(`button[value=save]`))); e != nil {
				t.Fatal(e)
			}
			run(has("Saved."))
			if ws := f.workspace(); ws.AutoChannels || len(ws.Channels) != 1 || ws.Channels[0] != "CFIXTURE" {
				t.Errorf("channel picker saved %v %v", ws.AutoChannels, ws.Channels)
			}
		})
	}
}
