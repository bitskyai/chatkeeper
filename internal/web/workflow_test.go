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
	"testing"
	"time"
)

type workflowFixture struct {
	t       *testing.T
	a       *App
	fake    *slacktest.Server
	home    string
	mu      sync.Mutex
	deletes int
	runs    int
}

// newWorkflowFixture runs a desktop app connected to the fake source over
// Socket Mode. The root carries only the delete-approval reaction (no archive
// reaction), so archiving proves the step itself is the trigger.
func newWorkflowFixture(t *testing.T, steps bool) *workflowFixture {
	f := &workflowFixture{t: t, fake: slacktest.New(t), home: t.TempDir()}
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
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-synthetic")
	t.Setenv("SLACK_APP_TOKEN", "xapp-synthetic")
	t.Setenv("WORKFLOW_DELETE_TOKEN", "xoxb-synthetic")
	cfg := fmt.Sprintf("workspaces:\n - id: fixture\n   platform: slack\n   team_id: TFIXTURE\n   channels: [CFIXTURE]\n   workflow_steps: %t\n   storage: {type: folder, path: archive}\n   cleanup: {enabled: true, token_env: WORKFLOW_DELETE_TOKEN, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}\n", steps)
	if e := os.WriteFile(filepath.Join(f.home, "config.yaml"), []byte(cfg), 0600); e != nil {
		t.Fatal(e)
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
	f.mu.Unlock()
	f.fake.Emit("TFIXTURE", map[string]any{"type": "function_executed", "function": map[string]any{"callback_id": callback}, "inputs": inputs, "function_execution_id": id, "workflow_execution_id": "Wx1", "bot_access_token": "xwfp-synthetic", "event_ts": "1000000000.000002"})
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

	posts := 0
	confirmDelete := func(inputs map[string]any) slacktest.Completion {
		t.Helper()
		id := f.start(pluginapi.ActionDeleteThread, inputs)
		posts++
		nonce, ts := f.confirmation(posts, "UOWNER")
		f.click("UOWNER", "chatkeeper_step_confirm", nonce, ts)
		return f.wait(id)
	}
	wantError(t, confirmDelete(map[string]any{"message_link": link, "user_id": "UOWNER"}), "not archived")
	wantError(t, f.run(pluginapi.ActionArchiveThread, map[string]any{"channel_id": "CNOTCAPTURED", "message_ts": "1000000000.000001"}), "does not capture this channel")
	wantError(t, f.run(pluginapi.ActionArchiveThread, map[string]any{"message_link": "https://example.com/archives/CFIXTURE/p1000000000000001"}), "not a Slack message link")
	wantError(t, f.run("unknown_step", map[string]any{}), "not supported")

	c := f.run(pluginapi.ActionArchiveThread, map[string]any{"message_link": link, "user_id": "UOTHER"})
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

	c = f.run(pluginapi.ActionSearchArchive, map[string]any{"query": "Deploy", "limit": 3})
	out, _ = c.Body["outputs"].(map[string]any)
	var results []map[string]any
	if c.Method != "functions.completeSuccess" || out["result_count"] != float64(1) || !strings.Contains(fmt.Sprint(out["results_text"]), "/view/fixture/CFIXTURE/1000000000.000001") || json.Unmarshal([]byte(fmt.Sprint(out["results_json"])), &results) != nil || len(results) != 1 || results[0]["root_ts"] != "1000000000.000001" {
		t.Fatal("search outputs", c.Method, c.Body)
	}
	wantError(t, f.run(pluginapi.ActionSearchArchive, map[string]any{"query": "  "}), "enter words")

	// The Person input alone never authorizes deletion.
	wantError(t, f.run(pluginapi.ActionDeleteThread, map[string]any{"message_link": link, "user_id": "UOTHER"}), "cleanup owners")
	wantError(t, f.run(pluginapi.ActionDeleteThread, map[string]any{"message_link": link}), "cleanup owners")
	// A workflow author spoofs the owner as Person: the owner is asked, and
	// clicks by anyone else, replayed or on another message, do nothing.
	id := f.start(pluginapi.ActionDeleteThread, map[string]any{"message_link": link, "user_id": "UOWNER"})
	posts++
	nonce, ts := f.confirmation(posts, "UOWNER")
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
	page := send("GET", "/settings/workflow?workspace=fixture", nil)
	if page.Code != 200 {
		t.Fatal(page.Code, page.Body.String())
	}
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body.String())[1]
	w := send("POST", "/settings/workflow", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "enabled": {"true"}, "action": {"save"}})
	if w.Code != http.StatusSeeOther {
		t.Fatal("toggle", w.Code, w.Body.String())
	}
	b, _ := os.ReadFile(filepath.Join(f.home, "config.yaml"))
	if !strings.Contains(string(b), "workflow_steps: true") {
		t.Fatal("toggle not saved", string(b))
	}
	body := send("GET", "/settings/workflow?workspace=fixture", nil).Body.String()
	for _, want := range []string{"checked", "Archive thread", "Delete thread from Slack", "Search archive", "function_executed", "function_runtime: remote", "Steps from apps"} {
		if !strings.Contains(body, want) {
			t.Fatal("workflow settings page missing", want)
		}
	}
	if !strings.Contains(send("GET", "/settings/", nil).Body.String(), "/settings/workflow?workspace=fixture") {
		t.Fatal("settings does not link workflow steps")
	}
	// Steps answer as enabled once the reload restarts capture.
	f.waitConnected()
	c := f.run(pluginapi.ActionSearchArchive, map[string]any{"query": "nothing"})
	if c.Method != "functions.completeSuccess" {
		t.Fatal("toggle did not enable steps", c.Body)
	}
}

func TestWorkflowExportAndSaveFile(t *testing.T) {
	f := newWorkflowFixture(t, true)
	link := "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"
	c := f.run(pluginapi.ActionExportThread, map[string]any{"message_link": link, "user_id": "UOWNER"})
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
	out, _ = f.run(pluginapi.ActionExportThread, map[string]any{"message_link": link, "format": "markdown"}).Body["outputs"].(map[string]any)
	if out["thread_json"] != "" || out["thread_text"] != "" || out["thread_markdown"] == "" {
		t.Fatal("format filter", out)
	}
	wantError(t, f.run(pluginapi.ActionExportThread, map[string]any{"message_link": link, "format": "pdf"}), "format must be")

	// Save thread file writes into a subfolder of the export folder; the
	// subfolder name cannot escape it.
	c = f.run(pluginapi.ActionSaveFile, map[string]any{"message_link": link, "format": "markdown", "folder": "../../escape"})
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
	f := newWorkflowFixture(t, true)
	root := pluginapi.Message{"ts": "1000000000.000001", "user": "UBOT", "text": "Long thread", "reply_count": 300, "thread_ts": "1000000000.000001"}
	thread := []map[string]any{root}
	for i := 0; i < 300; i++ {
		thread = append(thread, map[string]any{"ts": fmt.Sprintf("1000000001.%06d", i+1), "user": "UBOT", "text": strings.Repeat("words ", 40), "thread_ts": "1000000000.000001"})
	}
	f.fake.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": thread})
	}
	c := f.run(pluginapi.ActionExportThread, map[string]any{"channel_id": "CFIXTURE", "message_ts": "1000000000.000001"})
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

// Private conversations: the step's Person is author-chosen, so search hides
// them and thread steps need a confirmed member.
func TestWorkflowPrivateChannelNeedsConfirmedMember(t *testing.T) {
	f := newWorkflowFixture(t, true)
	f.fake.Overrides["conversations.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"is_private":true,"is_member":true}}`, r.URL.Query().Get("channel"))
	}
	link := "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"
	posts := map[string]int{}
	confirmed := func(callback, person, clicker string) slacktest.Completion {
		t.Helper()
		id := f.start(callback, map[string]any{"message_link": link, "user_id": person})
		posts[person]++
		nonce, ts := f.confirmation(posts[person], person)
		f.click(clicker, "chatkeeper_step_confirm", nonce, ts)
		return f.wait(id)
	}
	wantError(t, f.run(pluginapi.ActionExportThread, map[string]any{"message_link": link}), "private conversation")
	if c := confirmed(pluginapi.ActionArchiveThread, "UOWNER", "UOWNER"); c.Method != "functions.completeSuccess" {
		t.Fatal("member archive", c.Body)
	}
	// Search never returns a private channel without a confirmed member.
	out, _ := f.run(pluginapi.ActionSearchArchive, map[string]any{"query": "Deploy", "user_id": "UOWNER"}).Body["outputs"].(map[string]any)
	if out["result_count"] != float64(0) || strings.Contains(fmt.Sprint(out["results_json"]), "Deploy") {
		t.Fatal("search leaked a private channel", out)
	}
	// A confirmed person who is not a member gets nothing.
	c := confirmed(pluginapi.ActionExportThread, "UOTHER", "UOTHER")
	wantError(t, c, "not a member")
	if strings.Contains(fmt.Sprint(c.Body), "Deploy notes") {
		t.Fatal("export leaked content to a non-member")
	}
	c = confirmed(pluginapi.ActionExportThread, "UOWNER", "UOWNER")
	if out, _ := c.Body["outputs"].(map[string]any); c.Method != "functions.completeSuccess" || out["title"] != "Deploy notes" {
		t.Fatal("member export", c.Body)
	}
	if f.fake.Calls("conversations.members") == 0 {
		t.Fatal("membership never checked")
	}
	// Unknown visibility denies.
	f2 := newWorkflowFixture(t, true)
	f2.fake.Overrides["conversations.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":false,"error":"channel_not_found"}`)
	}
	wantError(t, f2.run(pluginapi.ActionExportThread, map[string]any{"message_link": link, "user_id": "UOWNER"}), "could not check")
}

// The Socket Mode reader never waits on step work: while one step's Slack
// lookup hangs, other envelopes are still read, acknowledged and run.
func TestWorkflowSlowStepDoesNotBlockReader(t *testing.T) {
	f := newWorkflowFixture(t, true)
	release, entered := make(chan struct{}), make(chan struct{}, 1)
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
	defer close(release)
	slow := f.start(pluginapi.ActionExportThread, map[string]any{"channel_id": "CFIXTURE", "message_ts": "1000000000.000009"})
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("slow lookup never started")
	}
	acks := f.fake.Acknowledgements()
	started := time.Now()
	c := f.run(pluginapi.ActionSearchArchive, map[string]any{"query": "anything"})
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
