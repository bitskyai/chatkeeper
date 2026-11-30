//go:build !noslack && !windows

package web

import (
	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSimpleTryPendingActions(t *testing.T) {
	for _, action := range []string{"keep", "delete_now"} {
		t.Run(action, func(t *testing.T) {
			f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 10}}`)
			f.react("white_check_mark", "UOWNER", true)
			f.react("wastebasket", "UOWNER", true)
			f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
			entry, _ := f.a.Manager.Entry("fixture")
			z := &wizard{Simple: true, Platform: entry.Plugin.Manifest().ID, Step: 2, Workspace: "fixture", Data: pluginapi.SetupState{}, Credentials: entry.Credentials, TestStarted: time.Now()}
			w := httptest.NewRecorder()
			f.a.simpleTry(w, httptest.NewRequest("GET", "/setup/step", nil), "csrf", z, entry.Plugin)
			for _, want := range []string{`value="keep"`, `value="delete_now"`, "Keep in Slack", "Delete now", "Deleting in"} {
				if !strings.Contains(w.Body.String(), want) {
					t.Fatalf("Try it missing %q", want)
				}
			}
			form := url.Values{"action": {action}, "channel": {"CFIXTURE"}, "root": {builtinRoot}}
			r := httptest.NewRequest("POST", "/setup/run", strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			_ = r.ParseForm()
			w = httptest.NewRecorder()
			f.a.simpleTry(w, r, "csrf", z, entry.Plugin)
			status := statusSkipped
			if action == "delete_now" {
				status = statusDone
			}
			f.waitRun(action, stepIs(stepDelete, status))
			f.mu.Lock()
			deletes := f.deletes
			f.mu.Unlock()
			if action == "keep" && deletes != 0 {
				t.Fatal("kept thread was deleted")
			}
			if action == "delete_now" && deletes != 1 {
				t.Fatalf("want one deleted message, got %d", deletes)
			}
		})
	}
}

// The Try it screen polls every few seconds while a person waits for the
// test thread. It reads the stored channel list: asking the platform on each
// poll used up the calls that saving and deleting the thread need.
func TestSimpleTryPollsDoNotListChannels(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 10}}`)
	path := filepath.Join(f.home, "config.yaml")
	cfg, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte(strings.Replace(string(cfg), "channels: [CFIXTURE]", "channels: auto", 1)), 0600); e != nil {
		t.Fatal(e)
	}
	if e = f.a.Manager.Reload(); e != nil {
		t.Fatal(e)
	}
	f.waitConnected()
	entry, _ := f.a.Manager.Entry("fixture")
	if !entry.Workspace.AutoChannels {
		t.Fatal("fixture does not watch every channel it is in")
	}
	z := &wizard{Simple: true, Platform: entry.Plugin.Manifest().ID, Step: 2, Workspace: "fixture", Data: pluginapi.SetupState{}, Credentials: entry.Credentials, TestStarted: time.Now()}
	poll := func() string {
		w := httptest.NewRecorder()
		f.a.simpleTry(w, httptest.NewRequest("GET", "/setup/step", nil), "csrf", z, entry.Plugin)
		return w.Body.String()
	}
	// The first view may wait for the first read of the list.
	if page := poll(); !strings.Contains(page, "on a thread in #fixture") {
		t.Fatal("Try it does not name the channel ChatKeeper is in")
	}
	slack.SettleFacts()
	listed := f.fake.Calls("conversations.list")
	for range 20 {
		if page := poll(); !strings.Contains(page, "on a thread in #fixture") {
			t.Fatal("a poll lost the channel")
		}
	}
	slack.SettleFacts()
	if got := f.fake.Calls("conversations.list"); got != listed {
		t.Fatalf("20 polls of Try it listed channels %d times", got-listed)
	}
}
