//go:build !noslack && !windows

package web

import (
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http/httptest"
	"net/url"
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
