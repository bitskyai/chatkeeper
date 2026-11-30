//go:build !noslack

package config

import (
	_ "github.com/bitskyai/chatkeeper/internal/plugins/all"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const valid = `server:
  host: 127.0.0.1
  port: 8787
workspaces:
  - id: fixture
    platform: slack
    team_id: TFIXTURE
    bot_token_env: FIXTURE_BOT_TOKEN
    channels: [CFIXTURE]
    storage:
      type: folder
      path: archive-data
    trigger:
      reactions: [white_check_mark]
      who: owner
      owners: [UOWNER]
`

func load(t *testing.T, s string, secrets bool) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if e := os.WriteFile(p, []byte(s), 0600); e != nil {
		t.Fatal(e)
	}
	return Load(p, secrets)
}
func TestLoad(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	c, e := load(t, valid, true)
	if e != nil || len(c.Workspaces) != 1 {
		t.Fatal(c, e)
	}
	if c.Workspaces[0].Workspace.PollInterval.Seconds() != 120 {
		t.Fatal(c)
	}
	if c.Workspaces[0].Credentials["bot_token"] != "xoxb-synthetic" {
		t.Fatal("missing scoped credential")
	}
}
func TestTriggerMatchModes(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	for _, mode := range []string{"", "any", "all"} {
		cfg := valid
		if mode != "" {
			cfg = strings.Replace(valid, "[white_check_mark]", "[white_check_mark, bookmark]\n      match: "+mode, 1)
		}
		c, e := load(t, cfg, true)
		if e != nil || c.Workspaces[0].Workspace.Trigger.Match != mode {
			t.Fatal(mode, e)
		}
	}
}
func TestOffline(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "")
	if _, e := load(t, valid, false); e != nil {
		t.Fatal(e)
	}
	if _, e := load(t, valid, true); e == nil {
		t.Fatal("missing secret accepted")
	}
}
func TestInvalidConfig(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	for name, s := range map[string]string{
		"unknown": valid + "unknown: true\n", "duplicate key": valid + "server: {}\n", "unknown workspace": strings.Replace(valid, "team_id:", "unexpected:", 1), "reserved": strings.Replace(valid, "id: fixture", "id: api", 1), "bad id": strings.Replace(valid, "id: fixture", "id: ../escape", 1), "bad team": strings.ReplaceAll(valid, "TFIXTURE", "wrong"), "empty reactions": strings.Replace(valid, "[white_check_mark]", "[]", 1), "duplicate reactions": strings.Replace(valid, "[white_check_mark]", "[white_check_mark, white_check_mark]", 1), "no owner": strings.Replace(valid, "[UOWNER]", "[]", 1), "bad who": strings.Replace(valid, "who: owner", "who: unknown", 1), "bad match": strings.Replace(valid, "who: owner", "who: owner\n      match: sometimes", 1), "poll zero": valid + "    poll_interval: 0\n", "poll bool": valid + "    poll_interval: true\n", "storage type": strings.Replace(valid, "type: folder", "type: git", 1), "inline token": valid + "    bot_token: secret\n", "cleanup invalid": valid + "    cleanup: {enabled: yes}\n", "duplicate channels": strings.Replace(valid, "[CFIXTURE]", "[CFIXTURE, CFIXTURE]", 1), "bad channels": strings.Replace(valid, "[CFIXTURE]", "[../escape]", 1), "multiple documents": valid + "---\n{}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, e := load(t, s, true); e == nil {
				t.Fatal("accepted invalid config")
			}
		})
	}
}
func TestPublicURL(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	with := func(v string) string {
		return strings.Replace(valid, "  port: 8787\n", "  port: 8787\n  public_url: "+v+"\n", 1)
	}
	for raw, want := range map[string]string{"https://keeper.example": "https://keeper.example", "https://keeper.example/": "https://keeper.example", "http://keeper.example:8080/chat/": "http://keeper.example:8080/chat", `"http://[::1]:9000"`: "http://[::1]:9000"} {
		c, e := load(t, with(raw), true)
		if e != nil || c.PublicURL != want {
			t.Errorf("%s: %v, %v", raw, c, e)
		}
	}
	for _, raw := range []string{`""`, "keeper.example", "ftp://keeper.example", "https://", "https://user@keeper.example", `"https://keeper.example?x=1"`, `"https://keeper.example/#top"`, "https://keeper.example:99999", `"https://keeper.example:"`, "17", `"https://keeper example"`} {
		if _, e := load(t, with(raw), true); e == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
func TestOverlap(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	second := strings.SplitN(valid, "workspaces:\n", 2)[1]
	second = strings.Replace(second, "id: fixture", "id: second", 1)
	for _, path := range []string{"archive-data", "archive-data/nested", "."} {
		if _, e := load(t, valid+strings.Replace(second, "path: archive-data", "path: "+path, 1), true); e == nil {
			t.Fatal(path)
		}
	}
}
func TestMixedTransportAndCleanupSecretIsolation(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	t.Setenv("SLACK_APP_TOKEN", "")
	t.Setenv("FIXTURE_APP_TOKEN", "xapp-synthetic")
	t.Setenv("FIXTURE_CLEANUP_TOKEN", "synthetic-cleanup-secret")
	second := strings.SplitN(valid, "workspaces:\n", 2)[1]
	second = strings.Replace(second, "id: fixture", "id: second", 1)
	second = strings.Replace(second, "path: archive-data", "path: second-data", 1)
	c, e := load(t, valid+"    cleanup: {enabled: false, token_env: FIXTURE_CLEANUP_TOKEN}\n"+second+"    app_token_env: FIXTURE_APP_TOKEN\n", true)
	if e != nil {
		t.Fatal(e)
	}
	if len(c.Workspaces) != 2 || c.Workspaces[0].Credentials["app_token"] != "" || c.Workspaces[1].Credentials["app_token"] != "xapp-synthetic" {
		t.Fatal("transport credentials mixed")
	}
	for _, entry := range c.Workspaces {
		for _, v := range entry.Credentials {
			if v == "synthetic-cleanup-secret" {
				t.Fatal("archive resolved cleanup credential")
			}
		}
	}
}
func TestAppTokenValidation(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	for _, token := range []string{"bad", "xapp-", "xapp-with space", "xapp-with\nline"} {
		t.Setenv("SLACK_APP_TOKEN", token)
		if _, e := load(t, valid, true); e == nil {
			t.Fatal("invalid app token accepted")
		}
	}
}
func TestBearerConfig(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	t.Setenv("CHATKEEPER_API_TOKEN", "synthetic-bearer")
	c, e := load(t, valid, true)
	if e != nil || c.Token["bearer"] != "synthetic-bearer" {
		t.Fatal(e)
	}
	t.Setenv("CHATKEEPER_API_TOKEN", "bad token")
	if _, e = load(t, valid, true); e == nil {
		t.Fatal("invalid bearer accepted")
	}
	if _, e = load(t, valid, false); e != nil {
		t.Fatal("offline resolved bearer")
	}
}
func TestReservedWorkspaceNames(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	for _, name := range []string{"api", "mcp", "healthz", "view"} {
		if _, e := load(t, strings.Replace(valid, "id: fixture", "id: "+name, 1), true); e == nil {
			t.Fatal(name)
		}
	}
}

func TestPublicBindRequiresToken(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	t.Setenv("CHATKEEPER_API_TOKEN", "")
	t.Setenv("THREADKEEP_API_TOKEN", "")
	for _, host := range []string{"0.0.0.0", "::", "example.invalid"} {
		if _, e := load(t, strings.Replace(valid, "127.0.0.1", "\""+host+"\"", 1), true); e == nil {
			t.Errorf("public bind %s without token accepted", host)
		}
	}
}

func TestBindTokenAndLoopback(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	t.Setenv("THREADKEEP_API_TOKEN", "")
	for _, token := range []string{"", "synthetic-bearer"} {
		t.Setenv("CHATKEEPER_API_TOKEN", token)
		for _, host := range []string{"127.0.0.1", "::1", "0.0.0.0", "::"} {
			_, e := load(t, strings.Replace(valid, "127.0.0.1", "\""+host+"\"", 1), true)
			if (e == nil) != (token != "" || Loopback(host)) {
				t.Fatal(host, token != "", e)
			}
		}
	}
}

func TestCleanupPolicyDefaultsAndOptIn(t *testing.T) {
	c, e := load(t, valid, false)
	if e != nil {
		t.Fatal(e)
	}
	p := c.Workspaces[0].Workspace.Cleanup
	if p.Enabled || p.AllowOthers || p.OwnOnly || p.MinAge.Hours() != 24 || p.TokenEnv != "CHATKEEPER_CLEANUP_TOKEN" {
		t.Fatalf("unsafe defaults %+v", p)
	}
	c, e = load(t, valid+"    cleanup: {enabled: true, allow_others: true, own_only: true, min_age_hours: 48, token_env: FIXTURE_CLEANUP_TOKEN}\n", false)
	if e != nil {
		t.Fatal(e)
	}
	p = c.Workspaces[0].Workspace.Cleanup
	if !p.Enabled || !p.AllowOthers || !p.OwnOnly || p.MinAge.Hours() != 48 || p.TokenEnv != "FIXTURE_CLEANUP_TOKEN" {
		t.Fatal(p)
	}
	for _, value := range []string{"{enabled: 1}", "{own_only: 1}", "{allow_others: yes}", "{min_age_hours: -1}", "{min_age_hours: 1e-20}", "{allow_zero_age: 1}", "{min_age_hours: .inf}", "{token_env: '../secret'}"} {
		if _, e := load(t, valid+"    cleanup: "+value+"\n", false); e == nil {
			t.Fatal("accepted unsafe policy", value)
		}
	}
}

func TestCleanupZeroAgeRequiresExplicitOptIn(t *testing.T) {
	if _, e := load(t, valid+"    cleanup: {min_age_hours: 0}\n", false); e == nil {
		t.Fatal("zero age accepted without opt-in")
	}
	if _, e := load(t, valid+"    cleanup: {min_age_hours: 0, allow_zero_age: true}\n", false); e != nil {
		t.Fatal(e)
	}
}

func TestBuiltinWorkflowConfig(t *testing.T) {
	t.Setenv("FIXTURE_BOT_TOKEN", "xoxb-synthetic")
	approval := "    cleanup: {enabled: true, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}\n"
	c, e := load(t, valid, true)
	if e != nil {
		t.Fatal(e)
	}
	ws := c.Workspaces[0].Workspace
	if !ws.Builtin() || ws.WorkflowSteps || ws.Workflow.SaveFile.Enabled || ws.Workflow.Notify.Enabled || ws.Workflow.Delete.Enabled || ws.Workflow.SaveFile.Format != "markdown" || ws.Workflow.Delete.Undo != DefaultUndo || ws.Workflow.Delete.Marker != "" || ws.Workflow.Delete.InThread || ws.ApprovalInThread() {
		t.Fatalf("defaults: %+v", ws.Workflow)
	}
	if c, e = load(t, valid+"    workflow_steps: true\n", true); e != nil || c.Workspaces[0].Workspace.Builtin() {
		t.Fatal("legacy workflow_steps must keep builder mode", e)
	}
	// The automation steps run beside the rule; steps_off remembers a
	// user's choice.
	if c, e = load(t, valid+"    workflow_steps: true\n    workflow: {mode: builtin}\n", true); e != nil || !c.Workspaces[0].Workspace.Builtin() || !c.Workspaces[0].Workspace.WorkflowSteps {
		t.Fatal("steps beside the rule", e)
	}
	if c, e = load(t, valid+"    workflow_steps: false\n    workflow: {mode: builtin, steps_off: true}\n", true); e != nil || !c.Workspaces[0].Workspace.Workflow.StepsOff {
		t.Fatal("steps_off", e)
	}
	// Save has its own switch, on unless turned off. The other steps work
	// from the saved copy: none may be on, and nothing may delete, while
	// Save is off.
	if c, e = load(t, valid+"    workflow: {mode: builtin, save: {enabled: false}}\n", true); e != nil || !c.Workspaces[0].Workspace.Workflow.SaveOff {
		t.Fatal("save off", e)
	}
	if c, e = load(t, valid+"    workflow: {mode: builtin, save: {enabled: true}, save_file: {enabled: true}}\n", true); e != nil || c.Workspaces[0].Workspace.Workflow.SaveOff {
		t.Fatal("save on", e)
	}
	for _, step := range []string{"save_file: {enabled: true}", "notify: {enabled: true, reaction: inbox_tray}", "delete: {enabled: true}", "save: {enabled: 1}", "save: {on: true}"} {
		if _, e = load(t, valid+"    workflow: {mode: builtin, save: {enabled: false}, "+step+"}\n", true); e == nil {
			t.Fatalf("Save off with %s was accepted", step)
		}
	}
	if _, e = load(t, valid+approval+"    workflow: {mode: builtin, save: {enabled: false}}\n", true); e == nil {
		t.Fatal("Save off with deleting on was accepted")
	}
	full := valid + approval + "    workflow: {mode: builtin, save_file: {enabled: true, format: txt, folder: \"{channel}/{yyyy}\"}, notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 2.5}}\n"
	if c, e = load(t, full, true); e != nil {
		t.Fatal(e)
	}
	marked := valid + approval + "    workflow: {notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 1, marker: hourglass_flowing_sand, in_thread: true}}\n"
	if c, e := load(t, marked, true); e != nil || c.Workspaces[0].Workspace.Workflow.Delete.Marker != "hourglass_flowing_sand" || !c.Workspaces[0].Workspace.ApprovalInThread() {
		t.Fatal("marker and in_thread", e)
	}
	wf := c.Workspaces[0].Workspace.Workflow
	if wf.SaveFile.Format != "text" || wf.SaveFile.Folder != "{channel}/{yyyy}" || wf.Notify.Reaction != "inbox_tray" || !wf.Delete.Enabled || wf.Delete.Undo.Seconds() != 150 {
		t.Fatalf("parsed: %+v", wf)
	}
	for name, s := range map[string]string{
		"bad mode":           valid + "    workflow: {mode: zapier}\n",
		"mode contradicts":   valid + "    workflow_steps: false\n    workflow: {mode: builder}\n",
		"unknown key":        valid + "    workflow: {archive: {}}\n",
		"bad format":         valid + "    workflow: {save_file: {format: pdf}}\n",
		"absolute folder":    valid + "    workflow: {save_file: {folder: /etc}}\n",
		"parent folder":      valid + "    workflow: {save_file: {folder: \"a/../../b\"}}\n",
		"deep folder":        valid + "    workflow: {save_file: {folder: a/b/c/d/e}}\n",
		"drive folder":       valid + "    workflow: {save_file: {folder: \"C:/x\"}}\n",
		"notify is trigger":  valid + "    workflow: {notify: {reaction: white_check_mark}}\n",
		"notify is approval": valid + approval + "    workflow: {notify: {reaction: wastebasket}}\n",
		"bad notify name":    valid + "    workflow: {notify: {reaction: \"has space\"}}\n",
		"reply with delete":  valid + approval + "    workflow: {notify: {enabled: true, reply: true}, delete: {enabled: true}}\n",
		"undo too long":      valid + "    workflow: {delete: {undo_minutes: 1441}}\n",
		"undo negative":      valid + "    workflow: {delete: {undo_minutes: -1}}\n",
		"enabled not bool":   valid + "    workflow: {delete: {enabled: yes}}\n",
		"marker is trigger":  valid + "    workflow: {delete: {marker: white_check_mark}}\n",
		"marker is approval": valid + approval + "    workflow: {delete: {marker: wastebasket}}\n",
		"marker is notify":   valid + "    workflow: {notify: {reaction: inbox_tray}, delete: {marker: inbox_tray}}\n",
		"bad marker name":    valid + "    workflow: {delete: {marker: \"has space\"}}\n",
		"in_thread not bool": valid + "    workflow: {delete: {in_thread: 1}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, e := load(t, s, true); e == nil {
				t.Fatal("accepted invalid workflow")
			}
		})
	}
}
