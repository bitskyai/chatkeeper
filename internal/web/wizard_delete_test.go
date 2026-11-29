//go:build !noslack

package web_test

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/zalando/go-keyring"
)

// A new install shows the delete consent before saving; with the
// installer's token, Keep this on writes delete-by-default with the
// installer as the only owner. Without that token the choice is archive only.
func TestWizardDeleteConsentAndDefaults(t *testing.T) {
	keyring.MockInit()
	for _, tc := range []struct {
		name, user, choice string
		deletes            bool
		admin              bool
		optout             bool
	}{
		{"keep this on", "xoxp-synthetic-user", "delete", true, false, false},
		{"admin", "xoxp-synthetic-user", "delete", true, true, false},
		{"optional steps off", "xoxp-synthetic-user", "delete", true, true, true},
		{"archive only", "xoxp-synthetic-user", "keep", false, false, false},
		{"no user token", "", "delete", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := slacktest.New(t)
			fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xoxp-") {
					w.Header().Set("X-OAuth-Scopes", "chat:write,users:read,channels:history,groups:history")
					_, _ = w.Write([]byte(`{"ok":true,"team_id":"TFIXTURE","team":"Fixture","user_id":"UOWNER","user":"owner"}`))
					return
				}
				w.Header().Set("X-OAuth-Scopes", "channels:history,channels:read,groups:history,groups:read,reactions:read,reactions:write,users:read,files:read")
				_, _ = w.Write([]byte(`{"ok":true,"team_id":"TFIXTURE","team":"Fixture","user_id":"UBOT","user":"fixturebot","bot_id":"BFIXTURE"}`))
			}
			fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"ok":true,"user":{"id":"UOWNER","name":"owner","is_admin":%t}}`, tc.admin)
			}
			home := t.TempDir()
			cfgPath := filepath.Join(home, "config.yaml")
			_ = os.WriteFile(cfgPath, []byte("workspaces: []\n"), 0600)
			a, e := web.NewApp(web.Options{Home: home, Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch", HTTP: fake.Client()})
			if e != nil {
				t.Fatal(e)
			}
			defer a.Close()
			server := httptest.NewServer(a)
			defer server.Close()
			jar, _ := cookiejar.New(nil)
			c := &wizardClient{t: t, base: server.URL, http: &http.Client{Jar: jar}}
			c.do("GET", "/login?token=synthetic-launch", nil)
			c.do("POST", "/setup/start", url.Values{"platform": {"slack"}})
			form := url.Values{"bot_token": {"xoxb-synthetic"}, "action": {"continue"}}
			if tc.user != "" {
				form.Set("cleanup_token", tc.user)
			}
			c.do("POST", "/setup/step", form)
			c.expect("Your rule", "More options")
			if tc.user == "" && !strings.Contains(c.body, "can't delete them") {
				t.Fatal("no notice that nothing can be deleted without the user's token")
			}
			save := url.Values{"workspace": {"fixture"}, "storage": {filepath.Join(home, "data", "fixture")}, "after_archive": {tc.choice}, "save_file": {"on"}, "notify": {"on"}, "marker": {"on"}}
			if tc.optout {
				save.Del("save_file")
				save.Del("notify")
				save.Del("marker")
				save.Set("minutes", "10")
			}
			c.do("POST", "/setup/step", save)
			cfg, e := config.Load(cfgPath, false)
			if e != nil || len(cfg.Workspaces) != 1 {
				t.Fatal(e)
			}
			ws := cfg.Workspaces[0].Workspace
			wf := ws.Workflow
			if wf.Delete.Enabled != tc.deletes || ws.Cleanup.Enabled != tc.deletes || wf.SaveFile.Enabled == tc.optout || wf.Notify.Enabled == tc.optout || wf.Notify.Reaction != "inbox_tray" {
				t.Fatalf("defaults: %+v %+v", wf, ws.Cleanup)
			}
			if tc.user != "" && (ws.Trigger.Who != "owner" || ws.Trigger.Owners[0] != "UOWNER") {
				t.Fatal("the installer is not the owner", ws.Trigger)
			}
			wantMinutes := float64(1)
			if tc.optout {
				wantMinutes = 10
			}
			if tc.deletes && (wf.Delete.Undo.Minutes() != wantMinutes || (wf.Delete.Marker == "") != tc.optout || ws.Cleanup.AllowOthers != tc.admin || ws.CleanupApproval().Owners[0] != "UOWNER") {
				t.Fatalf("delete defaults: %+v %+v", wf.Delete, ws.Cleanup)
			}
		})
	}
}
