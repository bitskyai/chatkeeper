//go:build !noslack && !windows

package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/chromedp/chromedp"
)

// Isolate Settings acceptance from unrelated setup tasks while exercising the
// same T19/T20 definitions, actual app, runtime, filesystem and browser.
func TestSettingsAcceptanceTasks(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PR8_SYNTHETIC_BOT", "xoxb-synthetic")
	archive := filepath.Join(home, "ChatKeeper", "fixture")
	if e := os.MkdirAll(archive, 0700); e != nil {
		t.Fatal(e)
	}
	cfg := fmt.Sprintf("workspaces:\n- id: fixture\n  platform: slack\n  team_id: TFIXTURE\n  bot_token_env: PR8_SYNTHETIC_BOT\n  channels: [CFIXTURE]\n  storage: {path: %q}\n", archive)
	if e := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfg), 0600); e != nil {
		t.Fatal(e)
	}
	fake := slacktest.New(t)
	a, e := web.NewApp(web.Options{Home: home, Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch", HTTP: fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	server := httptest.NewServer(a)
	defer server.Close()
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.Env("TMPDIR=/tmp"))...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out := os.Getenv("PR8_HARNESS_ARTIFACTS")
	if out == "" {
		out = t.TempDir()
	}
	if e := os.MkdirAll(out, 0700); e != nil {
		t.Fatal(e)
	}
	h := &harness{ctx: ctx, home: home, out: out, base: server.URL}
	h.report.Mode = "fake-settings"
	if e := chromedp.Do(ctx, chromedp.Navigate(a.LaunchURL(server.URL))); e != nil {
		t.Fatal(e)
	}
	h.settingsTasks()
	if e := h.report.write(out); e != nil {
		t.Fatal(e)
	}
	for _, r := range h.report.Results {
		if r.Status != "PASS" {
			t.Errorf("%s: %s %s", r.ID, r.Status, r.Detail)
		}
	}
	if len(h.report.Results) < 2 {
		t.Fatal("Settings tasks did not run")
	}
}
