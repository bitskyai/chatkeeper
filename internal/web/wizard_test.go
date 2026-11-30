//go:build !noslack

package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/zalando/go-keyring"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type wizardClient struct {
	t      *testing.T
	base   string
	http   *http.Client
	csrf   string
	body   string
	header http.Header
}

var csrfPattern = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (c *wizardClient) do(method, path string, form url.Values) string {
	c.t.Helper()
	var res *http.Response
	var e error
	if method == "GET" {
		res, e = c.http.Get(c.base + path)
	} else {
		if form == nil {
			form = url.Values{}
		}
		form.Set("csrf", c.csrf)
		res, e = c.http.PostForm(c.base+path, form)
	}
	if e != nil {
		c.t.Fatal(e)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	c.body = html.UnescapeString(string(b))
	c.header = res.Header
	if m := csrfPattern.FindStringSubmatch(string(b)); m != nil {
		c.csrf = m[1]
	}
	if res.StatusCode != 200 {
		c.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, c.body)
	}
	return c.body
}
func (c *wizardClient) title() string {
	m := regexp.MustCompile(`<h1>([^<]*)</h1>`).FindStringSubmatch(c.body)
	if m == nil {
		return ""
	}
	return m[1]
}
func (c *wizardClient) expect(title string, contains ...string) {
	c.t.Helper()
	if c.title() != title {
		c.t.Fatalf("want page %q, got %q: %s", title, c.title(), regexp.MustCompile(`<div class="notice error"[^>]*>([^<]*)`).FindString(c.body))
	}
	for _, s := range contains {
		if !strings.Contains(c.body, s) {
			c.t.Fatalf("page %q lacks %q", title, s)
		}
	}
}

// TestWizardBackTestSkipPickerAndCheckNow drives the whole wizard over HTTP
// against the fake Slack server (no browser), covering Neo's alpha.2 feedback.
func TestWizardBackTestSkipPickerAndCheckNow(t *testing.T) {
	keyring.MockInit()
	fake := slacktest.New(t)
	// A token from another Slack app connects, but its hello names that app.
	fake.Overrides["apps.connections.open"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer xapp-other-app" {
			_, _ = w.Write([]byte(`{"ok":true,"url":"wss://socket.slack.com/socket?app=AOTHER"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"url":"wss://socket.slack.com/socket"}`))
	}
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	os.WriteFile(cfgPath, []byte("workspaces: []\n"), 0600)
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
	c.expect("Connect Slack", "Set up with an AI agent", `data-tokens="/setup/paste"`, "xoxb-", "xoxp-", "xapp-")
	c.do("POST", "/setup/step", url.Values{"bot_token": {"xoxb-synthetic"}, "action": {"test"}})
	c.expect("Connect Slack", "✓ Bot User OAuth Token", "Fixture")
	if strings.Contains(c.body, "xoxb-synthetic") {
		t.Fatal("secret rendered")
	}
	c.do("POST", "/setup/step", url.Values{"action": {"continue"}})
	c.expect("Your rule", "More options")
	c.do("POST", "/setup/back", nil)
	c.expect("Connect Slack", `data-paste`)
	c.do("POST", "/setup/step", url.Values{"action": {"continue"}})
	c.expect("Your rule")
	storage := filepath.Join(home, "data", "fixture")
	c.do("POST", "/setup/step", url.Values{"workspace": {"fixture"}, "storage": {storage}, "after_archive": {"keep"}, "reactions": {"fixture_parrot"}, "save_file": {"on"}, "notify": {"on"}})
	c.expect("Try it", "Post a test thread")
	fake.SetReaction("fixture_parrot")
	waitRunning(t, a)
	fake.Mark(true)
	a.Manager.CheckNow(context.Background(), "fixture")
	c.do("GET", "/setup/step", nil)
	c.expect("Try it", "Saved ✓")
	c.do("POST", "/setup/finish", nil)
	c.expect("Your threads, kept safe", "Make it instant")
	cfg, e := config.LoadWithResolver(cfgPath, true, func(k string) string { v, _, _ := a.Secrets.Get(k); return v })
	if e != nil || len(cfg.Workspaces) != 1 {
		t.Fatal(e)
	}
	// A new install runs the automation steps beside its rule.
	if ws := cfg.Workspaces[0].Workspace; !ws.WorkflowSteps || !ws.Builtin() {
		t.Fatalf("new install: steps %v, rule %v", ws.WorkflowSteps, ws.Builtin())
	}
	// setSteps rewrites the workspace as an older install had it: steps
	// is nil to leave workflow_steps out, and an empty mode drops
	// workflow.mode.
	setSteps := func(steps *bool, off bool, mode string) {
		t.Helper()
		var raw map[string]any
		_ = json.Unmarshal(cfg.Workspaces[0].Workspace.Settings, &raw)
		delete(raw, "workflow_steps")
		if steps != nil {
			raw["workflow_steps"] = *steps
		}
		wf := raw["workflow"].(map[string]any)
		if off {
			wf["steps_off"] = true
		} else {
			delete(wf, "steps_off")
		}
		delete(wf, "mode")
		if mode != "" {
			wf["mode"] = mode
		}
		if e := config.UpdateValidated(cfgPath, "fixture", raw, func(path string) error { _, err := config.Load(path, false); return err }); e != nil {
			t.Fatal(e)
		}
		if e := a.Manager.Reload(); e != nil {
			t.Fatal(e)
		}
	}
	no, yes := false, true
	// An install from before steps_off with workflow_steps and
	// workflow.mode left out runs only the built-in rule.
	setSteps(nil, false, "")
	if ws := a.Manager.List()[0].Entry.Workspace; ws.WorkflowSteps || !ws.Builtin() {
		t.Fatalf("older install: steps %v, rule %v", ws.WorkflowSteps, ws.Builtin())
	}
	// Enable instant capture reopens the app-level token step for the
	// polling-only workspace, rejects another app's token and saves a good one.
	upgrade := "/settings/upgrade?step=app_token&workspace=fixture"
	c.do("GET", "/", nil)
	// The dashboard's Make it instant opens the same paste box as setup,
	// with the step's instructions; the upgrade page stays available.
	c.expect("Your threads, kept safe", "Make it instant")
	// Without the app token Home and Rules say what is off in one line,
	// with a link to the same paste box; the workspace keeps working.
	const need = "Automation steps and instant capture need the app token (xapp-)."
	fix := regexp.MustCompile(`<a class="button small" href="/settings/connect\?step=app_token(&amp;|&)workspace=fixture">Paste app token</a>`)
	c.expect("Your threads, kept safe", need, "Working · checks every")
	if !fix.MatchString(c.body) {
		t.Fatal("Home does not link to the paste box")
	}
	c.do("GET", "/workflow?workspace=fixture", nil)
	if !strings.Contains(c.body, need) || !fix.MatchString(c.body) {
		t.Fatal("Rules does not ask for the app token")
	}
	c.do("GET", "/", nil)
	if !regexp.MustCompile(`href="/settings/connect\?step=app_token(&amp;|&)workspace=fixture"`).MatchString(c.body) {
		t.Fatal(regexp.MustCompile(`href="[^"]*connect[^"]*"`).FindAllString(c.body, -1))
	}
	c.do("GET", "/settings/connect?step=app_token&workspace=fixture", nil)
	c.expect("Make it instant", "paste the tokens", "App-Level Token", ">connections:write</code>", `class="perms" open`)
	// Only steps that declare an Upgrade can be reopened.
	for _, bad := range []string{"/settings/upgrade?step=bot_token&workspace=fixture", "/settings/upgrade?step=app_token&workspace=missing"} {
		if res, e := c.http.Get(c.base + bad); e != nil || res.StatusCode != http.StatusNotFound {
			t.Fatal(bad, res, e)
		} else {
			res.Body.Close()
		}
	}
	c.do("GET", upgrade, nil)
	c.expect("Add the app-level token", "https://app.slack.com/app-settings/TFIXTURE/AFIXTURE/general", "https://app.slack.com/app-settings/TFIXTURE/AFIXTURE/socket-mode", `data-copy="inline-1"`, ">connections:write</code>", "Save and enable")
	c.do("POST", "/settings/upgrade", url.Values{"workspace": {"fixture"}, "step": {"app_token"}, "app_token": {"xapp-other-app"}, "action": {"test"}})
	c.expect("Add the app-level token", "different Slack app (AOTHER) than your bot token (AFIXTURE)")
	if strings.Contains(c.body, "xapp-other-app") {
		t.Fatal("app token echoed")
	}
	c.do("POST", "/settings/upgrade", url.Values{"workspace": {"fixture"}, "step": {"app_token"}, "app_token": {"xapp-other-app"}, "action": {"save"}})
	c.expect("Add the app-level token", "different Slack app")
	c.do("POST", "/settings/upgrade", url.Values{"workspace": {"fixture"}, "step": {"app_token"}, "app_token": {"xapp-synthetic"}, "action": {"save"}})
	c.expect("Your threads, kept safe")
	if strings.Contains(c.body, "Make it instant") {
		t.Fatal("upgrade still offered after saving the token")
	}
	if strings.Contains(c.body, need) || strings.Contains(c.body, "Paste app token") {
		t.Fatal("app token still asked for after saving it")
	}
	c.do("GET", "/workflow?workspace=fixture", nil)
	if strings.Contains(c.body, need) || strings.Contains(c.body, "Paste app token") {
		t.Fatal("Rules still asks for the app token after saving it")
	}
	cfg, e = config.LoadWithResolver(cfgPath, true, func(k string) string { v, _, _ := a.Secrets.Get(k); return v })
	if e != nil || cfg.Workspaces[0].Credentials["app_token"] != "xapp-synthetic" {
		t.Fatal("app token not saved", e)
	}
	// Saving the app token turns the steps on beside the rule: the built-in
	// workflow keeps running.
	if ws := cfg.Workspaces[0].Workspace; !ws.WorkflowSteps || !ws.Builtin() {
		t.Fatalf("app token saved: steps %v, rule %v", ws.WorkflowSteps, ws.Builtin())
	}
	if ws := a.Manager.List()[0].Entry.Workspace; !ws.WorkflowSteps || !ws.Builtin() {
		t.Fatalf("running workspace: steps %v, rule %v", ws.WorkflowSteps, ws.Builtin())
	}
	saveToken := func() pluginapi.Workspace {
		t.Helper()
		c.do("POST", "/settings/upgrade", url.Values{"workspace": {"fixture"}, "step": {"app_token"}, "app_token": {"xapp-synthetic"}, "action": {"save"}})
		cfg, e = config.LoadWithResolver(cfgPath, true, func(k string) string { v, _, _ := a.Secrets.Get(k); return v })
		if e != nil {
			t.Fatal(e)
		}
		return cfg.Workspaces[0].Workspace
	}
	// A user who switched them off keeps them off.
	setSteps(&no, true, pluginapi.WorkflowBuiltin)
	if ws := saveToken(); ws.WorkflowSteps || !ws.Builtin() {
		t.Fatal("saving the app token undid the user's switch-off")
	}
	// An install from before steps_off that had them off: that is the
	// user's choice too, and it is recorded.
	setSteps(&no, false, "")
	if ws := saveToken(); ws.WorkflowSteps || !ws.Workflow.StepsOff || !ws.Builtin() {
		t.Fatalf("older off install: steps %v, steps_off %v, rule %v", ws.WorkflowSteps, ws.Workflow.StepsOff, ws.Builtin())
	}
	setSteps(&no, false, pluginapi.WorkflowBuiltin)
	if ws := saveToken(); ws.WorkflowSteps || !ws.Workflow.StepsOff {
		t.Fatal("older off install with a mode: steps turned on")
	}
	// Steps already on stay on, and the rule keeps running.
	setSteps(&yes, false, pluginapi.WorkflowBuiltin)
	if ws := saveToken(); !ws.WorkflowSteps || !ws.Builtin() {
		t.Fatal("steps on: rule stopped")
	}
	// The viewer shows glyphs and marks trigger reactions.
	c.do("GET", "/view/fixture/CFIXTURE/100.000001", nil)
	if !strings.Contains(c.body, "reaction trigger") || !strings.Contains(c.body, ":fixture_parrot:") {
		t.Fatal("viewer lacks trigger reaction", c.body)
	}
}

func waitRunning(t *testing.T, a *web.App) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range a.Manager.List() {
			if r.Runtime.Health().State == "running" {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("runtime did not start")
}

func TestPasteBatchDeadlineAndEnvironmentRecovery(t *testing.T) {
	for _, mode := range []string{"deadline", "replace", "omit"} {
		t.Run(mode, func(t *testing.T) {
			keyring.MockInit()
			fake := slacktest.New(t)
			t.Setenv("SLACK_BOT_TOKEN", "xoxb-synthetic")
			t.Setenv("SLACK_USER_TOKEN", "xoxp-revoked")
			fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
				if mode == "deadline" {
					<-r.Context().Done()
					return
				}
				if r.Header.Get("Authorization") == "Bearer xoxp-revoked" {
					fmt.Fprint(w, `{"ok":false,"error":"token_revoked"}`)
					return
				}
				user, scopes := "UBOT", "channels:history,channels:read,groups:history,groups:read,reactions:read,files:read,users:read"
				if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xoxp-") {
					user, scopes = "UOWNER", "chat:write,users:read,channels:history,groups:history"
				}
				w.Header().Set("X-OAuth-Scopes", scopes)
				fmt.Fprintf(w, `{"ok":true,"team":"Fixture","team_id":"TFIXTURE","user_id":%q}`, user)
			}
			fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"user":{"id":"UOWNER","name":"fixture","is_admin":true}}`)
			}
			a, err := web.NewApp(web.Options{Home: t.TempDir(), Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch", HTTP: fake.Client()})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			server := httptest.NewServer(a)
			defer server.Close()
			jar, _ := cookiejar.New(nil)
			c := &wizardClient{t: t, base: server.URL, http: &http.Client{Jar: jar}}
			c.do("GET", "/login?token=synthetic-launch", nil)
			c.do("POST", "/setup/start", url.Values{"platform": {"slack"}})
			form := url.Values{"action": {"credential"}, "saved": {"true"}}
			if mode == "replace" {
				form.Set("paste", "xoxp-new-synthetic")
			}
			if mode == "deadline" {
				form.Set("paste", "xoxp-new-synthetic\nxoxb-synthetic\nxapp-synthetic")
			}
			started := time.Now()
			c.do("POST", "/setup/step", form)
			if time.Since(started) > 3300*time.Millisecond {
				t.Fatal("batch checks exceeded shared deadline")
			}
			if strings.Contains(c.body, "xoxp-new-synthetic") || strings.Contains(c.body, "xoxb-synthetic") {
				t.Fatal("credential leaked")
			}
			var reply struct {
				Fields []struct{ Slot, State string }
			}
			if err = json.Unmarshal([]byte(c.body), &reply); err != nil {
				t.Fatal(err)
			}
			results := map[string]struct{ OK bool }{}
			for _, f := range reply.Fields {
				results[f.Slot] = struct{ OK bool }{f.State == "ok"}
			}
			if mode == "deadline" {
				if len(results) != 3 {
					t.Fatal("batch omitted a result")
				}
				for _, r := range results {
					if r.OK {
						t.Fatal("timed out token passed")
					}
				}
				return
			}
			if mode == "replace" && !results["cleanup_token"].OK {
				t.Fatal("environment token could not be replaced")
			}
			if mode == "omit" && results["cleanup_token"].OK {
				t.Fatal("revoked token passed")
			}
			c.do("POST", "/setup/step", url.Values{"action": {"continue"}})
			c.expect("Your rule")
		})
	}
}
