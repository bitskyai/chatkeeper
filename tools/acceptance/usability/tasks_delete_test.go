//go:build !noslack

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/chromedp/chromedp"
)

// A channel picker can remain open from the previous edit. Blindly clicking
// its summary again closes it and makes a visible channel appear missing.
func TestBrowserCarryChannelAlreadyOpen(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 for Chrome")
	}
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprint(open), func(t *testing.T) {
			home := t.TempDir()
			config := func(channels string) []byte {
				return []byte("workspaces:\n - id: fixture\n   platform: slack\n   team_id: TFIXTURE\n   channels: [" + channels + "]\n   trigger: {reactions: [file_cabinet], who: any}\n   storage: {type: folder, path: archive}\n")
			}
			path := filepath.Join(home, "config.yaml")
			if err := os.WriteFile(path, config("CFIXTURE"), 0600); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/save" {
					if err := os.WriteFile(path, config("CFIXTURE, COTHER"), 0600); err != nil {
						http.Error(w, "save failed", 500)
					}
					return
				}
				attr := ""
				if open {
					attr = "open"
				}
				fmt.Fprintf(w, `<!doctype html><html data-flow="simple"><h1>Rules</h1><details %s><summary aria-label="Channels">Channels</summary><label><input type="checkbox" onchange="fetch('/save',{method:'POST'})">other-channel</label></details></html>`, attr)
			}))
			defer server.Close()
			fake := slacktest.New(t)
			fake.Overrides["conversations.list"] = func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"channels":[{"id":"COTHER","name":"other-channel"}]}`)
			}
			alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.Env("TMPDIR=/tmp"))...)
			defer cancel()
			ctx, cancel := chromedp.NewContext(alloc)
			defer cancel()
			ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			h := &harness{ctx: ctx, home: home, out: t.TempDir(), client: fake.Client(), bot: "xoxb-synthetic", secondChannel: "COTHER", current: &result{ID: "channel"}, seenScreens: map[string]bool{}}
			if err := chromedp.Do(ctx, chromedp.Navigate(server.URL)); err != nil {
				t.Fatal(err)
			}
			if err := h.carryChannelSelected(true); err != nil {
				t.Fatal(err)
			}
			saved, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(saved), "CFIXTURE, COTHER") {
				t.Fatal("checkbox change was not persisted", err)
			}

		})
	}
}
