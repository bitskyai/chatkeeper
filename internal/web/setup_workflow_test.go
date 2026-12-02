//go:build !noslack

package web_test

import (
	"encoding/json"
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
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/zalando/go-keyring"
)

// setupToScreen2 connects a synthetic workspace with both tokens and
// returns the client on setup screen 2 and the settings file's path.
func setupToScreen2(t *testing.T, members ...string) (*wizardClient, string, string) {
	t.Helper()
	keyring.MockInit()
	fake := slacktest.New(t)
	if len(members) > 0 {
		// Other people of the workspace, beside the installer.
		fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
			list := []map[string]any{{"id": "UOWNER", "profile": map[string]any{"display_name": "Fixture owner"}}}
			for _, m := range members {
				list = append(list, map[string]any{"id": m, "profile": map[string]any{"display_name": "Person " + m}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "members": list})
		}
	}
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
		fmt.Fprint(w, `{"ok":true,"user":{"id":"UOWNER","name":"owner","is_admin":true}}`)
	}
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("workspaces: []\n"), 0600)
	a, e := web.NewApp(web.Options{Home: home, Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch", HTTP: fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { a.Close() })
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	c := &wizardClient{t: t, base: server.URL, http: &http.Client{Jar: jar}}
	c.do("GET", "/login?token=synthetic-launch", nil)
	c.do("POST", "/setup/start", url.Values{"platform": {"slack"}})
	c.do("POST", "/setup/step", url.Values{"bot_token": {"xoxb-synthetic"}, "cleanup_token": {"xoxp-synthetic-user"}, "action": {"continue"}})
	return c, cfgPath, home
}

// Setup screen 2 is the Workflow page's editor: the same cards and the
// same field names, with the sentence above and the consent below.
func TestSetupScreen2IsTheWorkflowEditor(t *testing.T) {
	c, _, _ := setupToScreen2(t)
	c.expect("Your rule", "Step 2 of 3", `id="wf-summary"`, "Starts when", "Save the thread", "Make a thread file", "Mark it in Slack", "Delete it from Slack",
		`name="reaction" value="file_cabinet"`, `name="notify_reaction" value="inbox_tray"`, `name="marker_reaction" value="hourglass_flowing_sand"`,
		`name="who" value="owner" checked`, `name="channel_mode" value="auto" checked`, `name="save_file"`, `name="save_format"`, `name="minutes"`,
		"Threads you mark will be deleted from Slack after they are saved.", "Keep this on and continue", "Save only")
	// Nothing is saved from this screen until the person continues.
	if strings.Contains(c.body, "data-rules") || strings.Contains(c.body, "data-confirm") {
		t.Fatal("setup screen 2 saves as it changes")
	}
}

// What is chosen on setup screen 2 is written by the same write path as
// the Workflow page, in the same field names.
func TestSetupScreen2SavesThroughTheWorkflowWritePath(t *testing.T) {
	c, cfgPath, home := setupToScreen2(t)
	c.do("POST", "/setup/step", url.Values{"workspace": {"fixture"}, "storage": {filepath.Join(home, "data", "fixture")}, "after_archive": {"delete"},
		"reaction": {"bookmark"}, "who": {"any"}, "minutes": {"10"}, "save_file": {"on"}, "save_format": {"text"}, "notify": {"on"}, "marker": {"on"}, "notify_reaction": {"eyes"}, "marker_reaction": {"pushpin"}})
	c.expect("Try it")
	cfg, e := config.Load(cfgPath, false)
	if e != nil || len(cfg.Workspaces) != 1 {
		t.Fatal(e, cfg)
	}
	ws := cfg.Workspaces[0].Workspace
	wf := ws.Workflow
	if strings.Join(ws.Trigger.Reactions, ",") != "bookmark" || ws.Trigger.Who != "any" || strings.Join(ws.Trigger.Owners, ",") != "UOWNER" {
		t.Fatalf("what starts it: %+v", ws.Trigger)
	}
	if !wf.SaveFile.Enabled || wf.SaveFile.Format != pluginapi.FormatText || !wf.Notify.Enabled || wf.Notify.Reaction != "eyes" || wf.Delete.Marker != "pushpin" || !wf.Delete.Enabled || wf.Delete.Undo.Minutes() != 10 {
		t.Fatalf("steps: %+v", wf)
	}
	// Anyone saves; only the installer deletes, with the same one emoji.
	if ap := ws.CleanupApproval(); strings.Join(ap.Owners, ",") != "UOWNER" || strings.Join(ap.Reactions, ",") != "bookmark" || !ws.Cleanup.Enabled {
		t.Fatalf("who deletes: %+v", ap)
	}
}

// A choice the write path refuses is said on screen 2, with what was
// chosen kept, and no half-made workspace is left behind.
func TestSetupScreen2RefusedChoiceLeavesNothing(t *testing.T) {
	c, cfgPath, home := setupToScreen2(t)
	form := url.Values{"workspace": {"fixture"}, "storage": {filepath.Join(home, "data", "fixture")}, "after_archive": {"delete"},
		"save_file": {"on"}, "notify": {"on"}, "marker": {"on"}, "minutes": {"10"}, "marker_reaction": {"file_cabinet"}}
	c.do("POST", "/setup/step", form)
	c.expect("Your rule", "Choose a different emoji; this one starts the workflow.", `<option value="10" selected>`)
	if cfg, e := config.Load(cfgPath, false); e != nil || len(cfg.Workspaces) != 0 {
		t.Fatalf("a refused setup left a workspace: %v %+v", e, cfg)
	}
	// The same name works once the choice is fixed.
	form.Set("marker_reaction", "eyes")
	c.do("POST", "/setup/step", form)
	c.expect("Try it")
	cfg, e := config.Load(cfgPath, false)
	if e != nil || len(cfg.Workspaces) != 1 || cfg.Workspaces[0].Workspace.Workflow.Delete.Marker != "eyes" {
		t.Fatal(e, cfg)
	}
}

// The mode chosen wins on setup screen 2: boxes left ticked under "You and
// these people" choose nobody once the person is back on "You".
func TestSetupScreen2YouIgnoresTickedPeople(t *testing.T) {
	for _, c := range []struct {
		who    string
		owners string
	}{{"owner", "UOWNER"}, {"", "UOWNER"}, {"people", "UOWNER,UANA"}} {
		t.Run("who="+c.who, func(t *testing.T) {
			w, cfgPath, home := setupToScreen2(t, "UANA", "UBEN")
			w.expect("Your rule", `data-people-picker data-name="owners"`)
			form := url.Values{"workspace": {"fixture"}, "storage": {filepath.Join(home, "data", "fixture")}, "after_archive": {"delete"},
				"owners": {"UANA"}, "minutes": {"1"}, "save_file": {"on"}, "notify": {"on"}, "marker": {"on"}}
			if c.who != "" {
				form.Set("who", c.who)
			}
			w.do("POST", "/setup/step", form)
			w.expect("Try it")
			cfg, e := config.Load(cfgPath, false)
			if e != nil || len(cfg.Workspaces) != 1 {
				t.Fatal(e, cfg)
			}
			ws := cfg.Workspaces[0].Workspace
			if got := strings.Join(ws.Trigger.Owners, ","); got != c.owners || ws.Trigger.Who != "owner" {
				t.Fatalf("who saves: %+v", ws.Trigger)
			}
			if got := strings.Join(ws.CleanupApproval().Owners, ","); got != c.owners {
				t.Fatalf("who deletes: %q, want %q", got, c.owners)
			}
		})
	}
	// Shown again after a refused choice, the screen keeps "You" and no tick.
	w, _, home := setupToScreen2(t, "UANA")
	w.do("POST", "/setup/step", url.Values{"workspace": {"fixture"}, "storage": {filepath.Join(home, "data", "fixture")}, "after_archive": {"delete"},
		"who": {"owner"}, "owners": {"UANA"}, "minutes": {"7"}})
	w.expect("Your rule", "Choose a listed number of minutes.", `name="who" value="owner" checked`)
	// Under "You and these people" the same post keeps the person chosen.
	kept, _, home2 := setupToScreen2(t, "UANA")
	kept.do("POST", "/setup/step", url.Values{"workspace": {"fixture"}, "storage": {filepath.Join(home2, "data", "fixture")}, "after_archive": {"delete"},
		"who": {"people"}, "owners": {"UANA"}, "minutes": {"7"}})
	kept.expect("Your rule", `name="who" value="people" checked`, `name="owners" value="UANA"`)
	if strings.Contains(w.body, `name="owners" value="UANA"`) || strings.Contains(w.body, "you and Person UANA") {
		t.Fatal("a person ticked under You is still chosen")
	}
}

// R24 on setup screen 2: the app's own bot, by the id its token answered
// with, cannot be saved as someone who may save and delete, and the refused
// setup leaves no workspace behind.
func TestSetupScreen2RefusesOwnBot(t *testing.T) {
	c, cfgPath, home := setupToScreen2(t, "UANA", "UBOT")
	c.expect("Your rule", `data-people-picker data-name="owners"`)
	form := url.Values{"workspace": {"fixture"}, "storage": {filepath.Join(home, "data", "fixture")}, "after_archive": {"delete"},
		"who": {"people"}, "owners": {"UANA", "UBOT"}, "minutes": {"1"}, "save_file": {"on"}, "notify": {"on"}, "marker": {"on"}}
	c.do("POST", "/setup/step", form)
	c.expect("Your rule", "ChatKeeper itself can")
	if cfg, e := config.Load(cfgPath, false); e != nil || len(cfg.Workspaces) != 0 {
		t.Fatalf("a refused setup left a workspace: %v %+v", e, cfg)
	}
	form["owners"] = []string{"UANA"}
	c.do("POST", "/setup/step", form)
	c.expect("Try it")
	cfg, e := config.Load(cfgPath, false)
	if e != nil || len(cfg.Workspaces) != 1 || strings.Join(cfg.Workspaces[0].Workspace.CleanupApproval().Owners, ",") != "UOWNER,UANA" {
		t.Fatal(e, cfg)
	}
}

// Setup screen 2 draws the same switch; Save and Delete are chosen there
// by the screen, so they are locked and say so.
func TestSetupStepsShareOneSwitch(t *testing.T) {
	c, _, _ := setupToScreen2(t)
	web.CheckStepSwitches(t, c.body, map[string][2]bool{"save": {true, true}, "file": {true, false}, "mark": {true, false}, "delete": {true, true}})
}
