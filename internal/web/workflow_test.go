//go:build !noslack && !windows

package web

import (
	"context"
	"encoding/json"
	"fmt"
	_ "github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var workflowRuns atomic.Int64

type workflowFixture struct {
	t       *testing.T
	a       *App
	fake    *slacktest.Server
	home    string
	mu      sync.Mutex
	deletes int
	runs    int
	// seen counts confirmation messages already used per person.
	seen map[string]int
	// workflow, when set, is the workflow run of every step; otherwise each
	// step is its own run, so cached approvals never carry over.
	workflow string
}

// newWorkflowFixture runs a desktop app connected to the fake source over
// Socket Mode. The root carries only the delete-approval reaction (no archive
// reaction), so archiving proves the step itself is the trigger.
func newWorkflowFixture(t *testing.T, steps bool, configure ...func(*workflowFixture)) *workflowFixture {
	f := &workflowFixture{t: t, fake: slacktest.New(t), home: t.TempDir(), seen: map[string]int{}}
	msg := pluginapi.Message{"ts": "1000000000.000001", "user": "UBOT", "text": "Deploy notes\nsecond line", "reply_count": 0, "reactions": []any{map[string]any{"name": "wastebasket", "users": []string{"UOWNER"}, "count": 1}}}
	deleted := false
	f.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UBOT"}`)
	}
	f.fake.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		gone := deleted
		f.mu.Unlock()
		if gone {
			fmt.Fprint(w, `{"ok":false,"error":"thread_not_found"}`)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": []any{msg}})
	}
	f.fake.Overrides["reactions.get"] = func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		gone := deleted
		f.mu.Unlock()
		if gone {
			fmt.Fprint(w, `{"ok":false,"error":"message_not_found"}`)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "message", "channel": "CFIXTURE", "message": msg})
	}
	f.fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"user":{"id":"UBOT","profile":{"display_name":"Fixture bot"}}}`)
	}
	f.fake.Overrides["conversations.history"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"messages":[]}`)
	}
	f.fake.Overrides["chat.delete"] = func(w http.ResponseWriter, r *http.Request) {
		if !f.a.Manager.IsSuspended("fixture") {
			t.Error("workflow deletion ran alongside capture")
		}
		f.mu.Lock()
		deleted = true
		f.deletes++
		f.mu.Unlock()
		fmt.Fprint(w, `{"ok":true,"channel":"CFIXTURE","ts":"1000000000.000001"}`)
	}
	for _, setup := range configure {
		setup(f)
	}
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-synthetic")
	t.Setenv("SLACK_APP_TOKEN", "xapp-synthetic")
	t.Setenv("WORKFLOW_DELETE_TOKEN", "xoxb-synthetic")
	cfg := fmt.Sprintf("workspaces:\n - id: fixture\n   platform: slack\n   team_id: TFIXTURE\n   channels: [CFIXTURE]\n   workflow_steps: %t\n   storage: {type: folder, path: archive}\n   cleanup: {enabled: true, token_env: WORKFLOW_DELETE_TOKEN, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}\n", steps)
	if e := os.WriteFile(filepath.Join(f.home, "config.yaml"), []byte(cfg), 0600); e != nil {
		t.Fatal(e)
	}
	for _, setup := range configure {
		setup(f)
	}
	var e error
	f.a, e = NewApp(Options{Home: f.home, Host: "127.0.0.1", Mode: "desktop", LaunchToken: "synthetic-launch", HTTP: f.fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(f.a.Close)
	if e = f.a.Manager.Reload(); e != nil {
		t.Fatal(e)
	}
	f.waitConnected()
	return f
}

func (f *workflowFixture) waitConnected() {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range f.a.Manager.List() {
			if h := r.Runtime.Health(); f.fake.Connected() && h.State == "running" && h.RealtimeConnected {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatal("socket mode never connected")
}

// run emits one function_executed event and waits for its completion.
func (f *workflowFixture) run(callback string, inputs map[string]any) slacktest.Completion {
	f.t.Helper()
	return f.wait(f.start(callback, inputs))
}

// start emits one function_executed event and returns its execution id.
func (f *workflowFixture) start(callback string, inputs map[string]any) string {
	f.t.Helper()
	f.mu.Lock()
	f.runs++
	id := fmt.Sprintf("Fx%d", f.runs)
	run := f.workflow
	if run == "" {
		// Unique across fixtures: approvals are process-wide.
		run = fmt.Sprintf("Wx%d", workflowRuns.Add(1))
	}
	f.mu.Unlock()
	f.fake.Emit("TFIXTURE", map[string]any{"type": "function_executed", "function": map[string]any{"callback_id": callback}, "inputs": inputs, "function_execution_id": id, "workflow_execution_id": run, "bot_access_token": "xwfp-synthetic", "event_ts": "1000000000.000002"})
	return id
}

// completed reports a step's completion, if any yet.
func (f *workflowFixture) completed(id string) (slacktest.Completion, bool) {
	for _, c := range f.fake.Completions() {
		if c.Body["function_execution_id"] == id {
			return c, true
		}
	}
	return slacktest.Completion{}, false
}

// confirmation waits for the n-th confirmation message (1-based) sent to user
// and returns its nonce and message ts.
func (f *workflowFixture) confirmation(n int, user string) (nonce, ts string) {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		seen := 0
		for i, p := range f.fake.Posts() {
			if p.Method != "chat.postMessage" || p.Body["channel"] != user {
				continue
			}
			if seen++; seen == n {
				if p.Token != "xoxb-synthetic" {
					f.t.Error("confirmation posted with the wrong credential")
				}
				b, _ := json.Marshal(p.Body["blocks"])
				m := regexp.MustCompile(`"value":"([0-9a-f]{32})"`).FindStringSubmatch(string(b))
				if m == nil {
					f.t.Fatal("confirmation has no buttons", string(b))
				}
				return m[1], fmt.Sprintf("2000000000.%06d", i+1)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatal("no confirmation sent to", user)
	return "", ""
}

// confirmNext returns the next unused confirmation sent to user.
func (f *workflowFixture) confirmNext(user string) (nonce, ts string) {
	f.t.Helper()
	f.mu.Lock()
	f.seen[user]++
	n := f.seen[user]
	f.mu.Unlock()
	return f.confirmation(n, user)
}

// runAs runs a step whose person is user and confirms it as user.
func (f *workflowFixture) runAs(user, callback string, inputs map[string]any) slacktest.Completion {
	f.t.Helper()
	in := map[string]any{"user_id": user}
	for k, v := range inputs {
		in[k] = v
	}
	id := f.start(callback, in)
	nonce, ts := f.confirmNext(user)
	f.confirm(user, nonce, ts, func() bool { _, done := f.completed(id); return done })
	return f.wait(id)
}

// confirm clicks Confirm until it took effect. The fake shows a confirmation
// message a moment before ChatKeeper has read Slack's answer to posting it,
// and a click in that moment names a message it does not know yet. Clicking
// a used button does nothing.
func (f *workflowFixture) confirm(user, nonce, ts string, took func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		f.click(user, "chatkeeper_step_confirm", nonce, ts)
		for i := 0; i < 25; i++ {
			if took() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	f.t.Fatal("confirmation click never took effect")
}

// click delivers a block_actions interaction as Slack would.
func (f *workflowFixture) click(user, action, nonce, ts string) {
	f.fake.EmitInteractive(map[string]any{"type": "block_actions", "team": map[string]any{"id": "TFIXTURE"}, "user": map[string]any{"id": user}, "container": map[string]any{"type": "message", "channel_id": "DFIXTURE", "message_ts": ts}, "actions": []any{map[string]any{"action_id": action, "value": nonce}}})
}

func (f *workflowFixture) wait(id string) slacktest.Completion {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, c := range f.fake.Completions() {
			if c.Body["function_execution_id"] == id {
				if c.Token != "xwfp-synthetic" {
					f.t.Error("step completed with the wrong credential")
				}
				return c
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatal("step never completed", id)
	return slacktest.Completion{}
}

func wantError(t *testing.T, c slacktest.Completion, text string) {
	t.Helper()
	if c.Method != "functions.completeError" || !strings.Contains(fmt.Sprint(c.Body["error"]), text) {
		t.Fatalf("want error containing %q, got %s %v", text, c.Method, c.Body)
	}
}

func TestWorkflowStepsOverSocketMode(t *testing.T) {
	f := newWorkflowFixture(t, true)
	link := "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"
	key := pluginapi.Key{Channel: "CFIXTURE", RootTS: "1000000000.000001"}

	confirmDelete := func(inputs map[string]any) slacktest.Completion {
		t.Helper()
		return f.runAs("UOWNER", pluginapi.ActionDeleteThread, inputs)
	}
	wantError(t, confirmDelete(map[string]any{"message_link": link, "user_id": "UOWNER"}), "not saved yet")
	wantError(t, f.run(pluginapi.ActionArchiveThread, map[string]any{"channel_id": "CNOTCAPTURED", "message_ts": "1000000000.000001"}), "does not save this channel")
	wantError(t, f.run(pluginapi.ActionArchiveThread, map[string]any{"message_link": "https://example.com/archives/CFIXTURE/p1000000000000001"}), "not a Slack message link")
	wantError(t, f.run("unknown_step", map[string]any{}), "not supported")
	// Without a message the error names the exact fix in the editor.
	if c := f.run(pluginapi.ActionArchiveThread, map[string]any{}); c.Method != "functions.completeError" || c.Body["error"] != "ChatKeeper: The step has no message link. In Slack, edit the step → Message link → {} Insert a variable → Link to the message that was reacted to." {
		t.Fatalf("missing message link error = %s %v", c.Method, c.Body)
	}

	// Every step that reads a thread needs its person to confirm, even in a
	// public channel: guests can run workflows.
	wantError(t, f.run(pluginapi.ActionArchiveThread, map[string]any{"message_link": link}), "Person running the workflow")
	c := f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": link})
	if c.Method != "functions.completeSuccess" {
		t.Fatal("archive failed", c.Body)
	}
	out, _ := c.Body["outputs"].(map[string]any)
	if out["message_count"] != float64(1) || out["thread_title"] != "Deploy notes" || !strings.HasSuffix(fmt.Sprint(out["archive_link"]), "/view/fixture/CFIXTURE/1000000000.000001") || out["thread_link"] == "" {
		t.Fatal("archive outputs", out)
	}
	store, e := storage.Open(filepath.Join(f.home, "archive"))
	if e != nil {
		t.Fatal(e)
	}
	if snap, e := store.Read(context.Background(), key); e != nil || snap == nil {
		t.Fatal("workflow archive not stored", e)
	}
	store.Close()

	if out["archive_id"] != "fixture/CFIXTURE/1000000000.000001" || !strings.HasPrefix(fmt.Sprint(out["json_path"]), filepath.Join(f.home, "exports", "fixture", "json")) {
		t.Fatal("archive ids", out)
	}
	var saved map[string]any
	if b, e := os.ReadFile(fmt.Sprint(out["json_path"])); e != nil || json.Unmarshal(b, &saved) != nil || saved["schema"] != "chatkeeper.thread.v1" {
		t.Fatal("archive json file", e)
	}

	wantError(t, f.run(pluginapi.ActionSearchArchive, map[string]any{"query": "Deploy"}), "Person running the workflow")
	c = f.runAs("UOWNER", pluginapi.ActionSearchArchive, map[string]any{"query": "Deploy", "limit": 3})
	out, _ = c.Body["outputs"].(map[string]any)
	var results []map[string]any
	if c.Method != "functions.completeSuccess" || out["result_count"] != float64(1) || !strings.Contains(fmt.Sprint(out["results_text"]), "/view/fixture/CFIXTURE/1000000000.000001") || json.Unmarshal([]byte(fmt.Sprint(out["results_json"])), &results) != nil || len(results) != 1 || results[0]["root_ts"] != "1000000000.000001" {
		t.Fatal("search outputs", c.Method, c.Body)
	}
	wantError(t, f.run(pluginapi.ActionSearchArchive, map[string]any{"query": "  "}), "Enter words")
	// "Search for" is words, often a variable such as a message link: FTS5
	// punctuation in it (a colon, a lone quote, a bracket) is searched as text.
	for _, q := range []string{"Deploy: notes", `"second line`, "(Deploy", "Deploy-notes"} {
		c = f.runAs("UOWNER", pluginapi.ActionSearchArchive, map[string]any{"query": q})
		out, _ = c.Body["outputs"].(map[string]any)
		if c.Method != "functions.completeSuccess" || out["result_count"] != float64(1) {
			t.Fatal("search with punctuation", q, c.Method, c.Body)
		}
	}

	// The Person input alone never authorizes deletion.
	wantError(t, f.run(pluginapi.ActionDeleteThread, map[string]any{"message_link": link, "user_id": "UOTHER"}), "allowed to delete")
	wantError(t, f.run(pluginapi.ActionDeleteThread, map[string]any{"message_link": link}), "allowed to delete")
	// A workflow author spoofs the owner as Person: the owner is asked, and
	// clicks by anyone else, replayed or on another message, do nothing.
	id := f.start(pluginapi.ActionDeleteThread, map[string]any{"message_link": link, "user_id": "UOWNER"})
	nonce, ts := f.confirmNext("UOWNER")
	f.click("UATTACKER", "chatkeeper_step_confirm", nonce, ts)
	f.click("UOWNER", "chatkeeper_step_confirm", nonce, "2000000000.999999")
	f.click("UOWNER", "chatkeeper_step_confirm", "00000000000000000000000000000000", ts)
	time.Sleep(300 * time.Millisecond)
	if _, done := f.completed(id); done || f.fake.Calls("chat.delete") != 0 {
		t.Fatal("a click by someone other than the named owner ran the step")
	}
	f.click("UOWNER", "chatkeeper_step_cancel", nonce, ts)
	wantError(t, f.wait(id), "cancelled")
	f.click("UOWNER", "chatkeeper_step_confirm", nonce, ts) // used buttons are dead
	time.Sleep(200 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("unauthorized step deleted")
	}

	c = confirmDelete(map[string]any{"channel_id": "CFIXTURE", "message_ts": "1000000000.000001", "user_id": "UOWNER"})
	out, _ = c.Body["outputs"].(map[string]any)
	if c.Method != "functions.completeSuccess" || out["status"] != "deleted" || out["deleted_count"] != float64(1) {
		t.Fatal("delete outputs", c.Method, c.Body)
	}
	f.mu.Lock()
	if f.deletes != 1 {
		t.Fatal("delete count", f.deletes)
	}
	f.mu.Unlock()
	var report string
	if e := f.a.db.QueryRow("SELECT report FROM cleanup_runs WHERE status='complete' ORDER BY id DESC LIMIT 1").Scan(&report); e != nil || !strings.Contains(report, `"status":"deleted"`) {
		t.Fatal("workflow cleanup run not logged", e, report)
	}
	store, e = storage.Open(filepath.Join(f.home, "archive"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	if snap, e := store.Read(context.Background(), key); e != nil || snap == nil || len(snap.SourceDeletedAt) != 1 {
		t.Fatal("archive lost after workflow delete", e)
	}
	// Capture resumes and reconnects; a repeat run reports the thread as cleaned.
	f.waitConnected()
	c = confirmDelete(map[string]any{"message_link": link, "user_id": "UOWNER"})
	out, _ = c.Body["outputs"].(map[string]any)
	if c.Method != "functions.completeSuccess" || out["status"] != "cleaned" || out["deleted_count"] != float64(0) {
		t.Fatal("repeat delete", c.Method, c.Body)
	}
	f.fake.AssertCredentials(t)
}

func TestWorkflowStepsOffAnswersEveryStep(t *testing.T) {
	f := newWorkflowFixture(t, false)
	wantError(t, f.run(pluginapi.ActionArchiveThread, map[string]any{"channel_id": "CFIXTURE", "message_ts": "1000000000.000001"}), "turned off")
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("disabled step reached the source")
	}
}

func TestWorkflowSettingsToggle(t *testing.T) {
	f := newWorkflowFixture(t, false)
	login := httptest.NewRecorder()
	f.a.ServeHTTP(login, httptest.NewRequest("GET", "http://127.0.0.1/login?token=synthetic-launch", nil))
	cookie := login.Result().Cookies()[0]
	send := func(method, path string, v url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, r)
		return w
	}
	page := send("GET", "/settings/integrations?workspace=fixture", nil)
	if page.Code != 200 {
		t.Fatal(page.Code, page.Body.String())
	}
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body.String())[1]
	w := send("POST", "/settings/integrations", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "enabled": {"true"}, "action": {"save"}})
	if w.Code != http.StatusSeeOther {
		t.Fatal("toggle", w.Code, w.Body.String())
	}
	b, _ := os.ReadFile(filepath.Join(f.home, "config.yaml"))
	if !strings.Contains(string(b), "workflow_steps: true") {
		t.Fatal("toggle not saved", string(b))
	}
	body := send("GET", "/settings/integrations?workspace=fixture", nil).Body.String()
	for _, want := range []string{"checked", "Archive thread", "Delete thread from Slack", "Search archive", "function_executed", "function_runtime: remote", "Steps from apps", `data-help-key="workflow.confirm"`, "/help/slack/workflow_add_step.png", "What ChatKeeper needs"} {
		if !strings.Contains(body, want) {
			t.Fatal("workflow settings page missing", want)
		}
	}
	if !strings.Contains(send("GET", "/settings/", nil).Body.String(), "/settings/integrations?workspace=fixture") {
		t.Fatal("settings does not link workflow steps")
	}
	// Switching off is remembered and keeps the rule.
	w = send("POST", "/settings/integrations", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"save"}})
	if w.Code != http.StatusSeeOther {
		t.Fatal("toggle off", w.Code, w.Body.String())
	}
	if b, _ = os.ReadFile(filepath.Join(f.home, "config.yaml")); !strings.Contains(string(b), "workflow_steps: false") || !strings.Contains(string(b), "steps_off: true") || !strings.Contains(string(b), "mode: builtin") {
		t.Fatal("switch-off not remembered", string(b))
	}
	w = send("POST", "/settings/integrations", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "enabled": {"true"}, "action": {"save"}})
	if b, _ = os.ReadFile(filepath.Join(f.home, "config.yaml")); w.Code != http.StatusSeeOther || !strings.Contains(string(b), "workflow_steps: true") || strings.Contains(string(b), "steps_off") || !strings.Contains(string(b), "mode: builtin") {
		t.Fatal("steps beside the rule not saved", string(b))
	}
	// Steps answer as enabled once the reload restarts capture.
	f.waitConnected()
	c := f.runAs("UOWNER", pluginapi.ActionSearchArchive, map[string]any{"query": "nothing"})
	if c.Method != "functions.completeSuccess" {
		t.Fatal("toggle did not enable steps", c.Body)
	}
}

func TestWorkflowExportAndSaveFile(t *testing.T) {
	f := newWorkflowFixture(t, true)
	// One workflow run: the first confirmation covers its later steps.
	f.workflow = "WxExport"
	link := "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"
	c := f.runAs("UOWNER", pluginapi.ActionExportThread, map[string]any{"message_link": link})
	if c.Method != "functions.completeSuccess" {
		t.Fatal("export failed", c.Body)
	}
	out, _ := c.Body["outputs"].(map[string]any)
	var doc map[string]any
	if json.Unmarshal([]byte(fmt.Sprint(out["thread_json"])), &doc) != nil || doc["schema"] != "chatkeeper.thread.v1" || doc["truncated"] != false {
		t.Fatal("thread_json", out["thread_json"])
	}
	if !strings.HasPrefix(fmt.Sprint(out["thread_markdown"]), "# Deploy notes\n") || !strings.Contains(fmt.Sprint(out["thread_text"]), "second line") {
		t.Fatal("renderings", out)
	}
	if out["title"] != "Deploy notes" || out["message_count"] != float64(1) || out["channel_id"] != "CFIXTURE" || out["root_ts"] != "1000000000.000001" || out["truncated"] != false || fmt.Sprint(out["participants"]) != "[UBOT]" || !strings.HasSuffix(fmt.Sprint(out["export_link"]), "/view/fixture/CFIXTURE/1000000000.000001/export.json") || !strings.HasSuffix(fmt.Sprint(out["file_name"]), "Deploy notes") {
		t.Fatal("export outputs", out)
	}
	// One format keeps the other outputs empty.
	out, _ = f.run(pluginapi.ActionExportThread, map[string]any{"message_link": link, "format": "markdown", "user_id": "UOWNER"}).Body["outputs"].(map[string]any)
	if out["thread_json"] != "" || out["thread_text"] != "" || out["thread_markdown"] == "" {
		t.Fatal("format filter", out)
	}
	wantError(t, f.run(pluginapi.ActionExportThread, map[string]any{"message_link": link, "format": "pdf"}), "format must be")

	// Save thread file writes into a subfolder of the export folder; the
	// subfolder name cannot escape it.
	c = f.run(pluginapi.ActionSaveFile, map[string]any{"message_link": link, "format": "markdown", "folder": "../../escape", "user_id": "UOWNER"})
	out, _ = c.Body["outputs"].(map[string]any)
	path := fmt.Sprint(out["file_path"])
	if c.Method != "functions.completeSuccess" || !strings.HasPrefix(path, filepath.Join(f.home, "exports", "fixture")+string(filepath.Separator)) || !strings.HasSuffix(path, ".md") || strings.Contains(path, "..") {
		t.Fatal("save file", c.Body)
	}
	b, e := os.ReadFile(path)
	if e != nil || !strings.HasPrefix(string(b), "# Deploy notes") || out["bytes"] != float64(len(b)) {
		t.Fatal("saved file", e)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatal("saved file is not private", st.Mode())
	}

	// The full export downloads from the signed-in viewer.
	login := httptest.NewRecorder()
	f.a.ServeHTTP(login, httptest.NewRequest("GET", "http://127.0.0.1/login?token=synthetic-launch", nil))
	r := httptest.NewRequest("GET", "http://127.0.0.1/view/fixture/CFIXTURE/1000000000.000001/export.json", nil)
	r.AddCookie(login.Result().Cookies()[0])
	w := httptest.NewRecorder()
	f.a.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"schema": "chatkeeper.thread.v1"`) || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("export download", w.Code, w.Body.String())
	}
}

// A thread longer than Slack's output limit keeps valid JSON, says it was
// truncated and links to the full export.
func TestWorkflowExportTruncatesLongThreads(t *testing.T) {
	root := pluginapi.Message{"ts": "1000000000.000001", "user": "UBOT", "text": "Long thread", "reply_count": 300, "thread_ts": "1000000000.000001"}
	thread := []map[string]any{root}
	for i := 0; i < 300; i++ {
		thread = append(thread, map[string]any{"ts": fmt.Sprintf("1000000001.%06d", i+1), "user": "UBOT", "text": strings.Repeat("words ", 40), "thread_ts": "1000000000.000001"})
	}
	f := newWorkflowFixture(t, true, func(f *workflowFixture) {
		f.fake.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": thread})
		}
	})
	c := f.runAs("UOWNER", pluginapi.ActionExportThread, map[string]any{"channel_id": "CFIXTURE", "message_ts": "1000000000.000001"})
	out, _ := c.Body["outputs"].(map[string]any)
	if c.Method != "functions.completeSuccess" || out["truncated"] != true || out["message_count"] != float64(301) {
		t.Fatal("long export", c.Method, out["truncated"], out["message_count"])
	}
	var doc map[string]any
	for _, k := range []string{"thread_json", "thread_markdown", "thread_text"} {
		if n := len(fmt.Sprint(out[k])); n > 39000 || n < 20000 {
			t.Fatal(k, "size", n)
		}
	}
	if json.Unmarshal([]byte(fmt.Sprint(out["thread_json"])), &doc) != nil || doc["truncated"] != true || doc["omitted_messages"].(float64) < 1 {
		t.Fatal("truncated json invalid")
	}
	if !strings.Contains(fmt.Sprint(out["thread_markdown"]), "more messages were left out") {
		t.Fatal("markdown truncation note missing")
	}
}

// Private conversations: only a confirmed member reads them, through thread
// steps or search.
func TestWorkflowPrivateChannelNeedsConfirmedMember(t *testing.T) {
	f := newWorkflowFixture(t, true, func(f *workflowFixture) {
		f.fake.Overrides["conversations.info"] = func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"is_private":true,"is_member":true}}`, r.URL.Query().Get("channel"))
		}
	})
	link := "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"
	wantError(t, f.run(pluginapi.ActionExportThread, map[string]any{"message_link": link}), "Person running the workflow")
	if c := f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": link}); c.Method != "functions.completeSuccess" {
		t.Fatal("member archive", c.Body)
	}
	// Search never returns a channel the confirmed person is not in.
	out, _ := f.runAs("UOTHER", pluginapi.ActionSearchArchive, map[string]any{"query": "Deploy"}).Body["outputs"].(map[string]any)
	if out["result_count"] != float64(0) || strings.Contains(fmt.Sprint(out["results_json"]), "Deploy") {
		t.Fatal("search leaked a channel to a non-member", out)
	}
	out, _ = f.runAs("UOWNER", pluginapi.ActionSearchArchive, map[string]any{"query": "Deploy"}).Body["outputs"].(map[string]any)
	if out["result_count"] != float64(1) {
		t.Fatal("member search", out)
	}
	// A confirmed person who is not a member gets nothing.
	c := f.runAs("UOTHER", pluginapi.ActionExportThread, map[string]any{"message_link": link})
	wantError(t, c, "not a member")
	if strings.Contains(fmt.Sprint(c.Body), "Deploy notes") {
		t.Fatal("export leaked content to a non-member")
	}
	c = f.runAs("UOWNER", pluginapi.ActionExportThread, map[string]any{"message_link": link})
	if out, _ := c.Body["outputs"].(map[string]any); c.Method != "functions.completeSuccess" || out["title"] != "Deploy notes" {
		t.Fatal("member export", c.Body)
	}
	if f.fake.Calls("conversations.members") == 0 {
		t.Fatal("membership never checked")
	}
	// Unknown membership denies.
	f2 := newWorkflowFixture(t, true, func(f *workflowFixture) {
		f.fake.Overrides["conversations.members"] = func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"ok":false,"error":"internal_error"}`)
		}
	})
	wantError(t, f2.runAs("UOWNER", pluginapi.ActionExportThread, map[string]any{"message_link": link}), "could not check")
}

// Public channels need a confirmed member too, since guests can run
// workflows; one click approves the rest of that workflow run for 24 hours,
// never another run, another person or another channel, and never a delete.
func TestWorkflowPublicChannelConfirmationIsCached(t *testing.T) {
	f := newWorkflowFixture(t, true)
	link := "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"
	wantError(t, f.runAs("UOTHER", pluginapi.ActionExportThread, map[string]any{"message_link": link}), "not a member")
	f.workflow = "WxCached"
	if c := f.runAs("UOWNER", pluginapi.ActionExportThread, map[string]any{"message_link": link}); c.Method != "functions.completeSuccess" {
		t.Fatal("confirmed export", c.Body)
	}
	dms := len(f.fake.Posts())
	for _, step := range []string{pluginapi.ActionArchiveThread, pluginapi.ActionSaveFile, pluginapi.ActionExportThread} {
		if c := f.run(step, map[string]any{"message_link": link, "user_id": "UOWNER"}); c.Method != "functions.completeSuccess" {
			t.Fatal("cached approval not reused", step, c.Body)
		}
	}
	if len(f.fake.Posts()) != dms {
		t.Fatal("cached approval asked again")
	}
	// Delete always asks.
	id := f.start(pluginapi.ActionDeleteThread, map[string]any{"message_link": link, "user_id": "UOWNER"})
	nonce, ts := f.confirmNext("UOWNER")
	f.click("UOWNER", "chatkeeper_step_cancel", nonce, ts)
	wantError(t, f.wait(id), "cancelled")
	// Search is its own scope; another run asks again.
	id = f.start(pluginapi.ActionSearchArchive, map[string]any{"query": "Deploy", "user_id": "UOWNER"})
	nonce, ts = f.confirmNext("UOWNER")
	f.click("UOWNER", "chatkeeper_step_confirm", nonce, ts)
	if c := f.wait(id); c.Method != "functions.completeSuccess" {
		t.Fatal("search", c.Body)
	}
	f.workflow = "WxOther"
	id = f.start(pluginapi.ActionExportThread, map[string]any{"message_link": link, "user_id": "UOWNER"})
	nonce, ts = f.confirmNext("UOWNER")
	f.click("UOWNER", "chatkeeper_step_cancel", nonce, ts)
	wantError(t, f.wait(id), "cancelled")
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("cached approval deleted")
	}
}

// The Socket Mode reader never waits on step work: while one step's Slack
// lookup hangs, other envelopes are still read, acknowledged and run.
func TestWorkflowSlowStepDoesNotBlockReader(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{}, 1)
	f := newWorkflowFixture(t, true, func(f *workflowFixture) {
		inner := f.fake.Overrides["conversations.replies"]
		f.fake.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("ts") == "1000000000.000009" {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-time.After(15 * time.Second):
				}
			}
			inner(w, r)
		}
	})
	defer close(release)
	slow := f.start(pluginapi.ActionExportThread, map[string]any{"channel_id": "CFIXTURE", "message_ts": "1000000000.000009"})
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("slow lookup never started")
	}
	acks := f.fake.Acknowledgements()
	started := time.Now()
	c := f.runAs("UOWNER", pluginapi.ActionSearchArchive, map[string]any{"query": "anything"})
	if c.Method != "functions.completeSuccess" || time.Since(started) > 5*time.Second {
		t.Fatal("a slow step blocked the reader", c.Method, time.Since(started))
	}
	if f.fake.Acknowledgements() <= acks {
		t.Fatal("envelope not acknowledged while a step was slow")
	}
	if _, done := f.completed(slow); done {
		t.Fatal("slow step finished early")
	}
}

// A cleanup owner who confirms but is not a member of the conversation,
// private or public, cannot authorize deleting its thread.
func TestWorkflowDeleteNeedsConfirmedMember(t *testing.T) {
	for _, private := range []bool{true, false} {
		f := newWorkflowFixture(t, true, func(f *workflowFixture) {
			f.fake.Overrides["conversations.info"] = func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"is_private":%t,"is_member":true}}`, r.URL.Query().Get("channel"), private)
			}
			f.fake.Overrides["conversations.members"] = func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"members":["UBOT","USOMEONE"]}`)
			}
		})
		link := "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"
		id := f.start(pluginapi.ActionDeleteThread, map[string]any{"message_link": link, "user_id": "UOWNER"})
		nonce, ts := f.confirmation(1, "UOWNER")
		f.click("UOWNER", "chatkeeper_step_confirm", nonce, ts)
		wantError(t, f.wait(id), "not a member")
		if f.fake.Calls("chat.delete") != 0 || f.fake.Calls("conversations.members") == 0 {
			t.Fatal("non-member owner authorized a delete", private)
		}
	}
}
