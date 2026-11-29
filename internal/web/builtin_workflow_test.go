//go:build !noslack && !windows

package web

import (
	"encoding/json"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/export"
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

const builtinRoot = "1000000000.000001"

var builtinKey = pluginapi.Key{Channel: "CFIXTURE", RootTS: builtinRoot}

// builtinFixture runs a desktop app on the fake source over Socket Mode with
// the built-in workflow. Root reactions are mutable so tests can add and
// remove the trigger and delete-approval reactions.
type builtinFixture struct {
	t         *testing.T
	a         *App
	fake      *slacktest.Server
	home      string
	mu        sync.Mutex
	reactions map[string][]string
	deleted   bool
	deletes   int
	// text is the root's text; replies are returned after the root.
	text    string
	replies []pluginapi.Message
	// history makes the channel history list the root, so the initial scan
	// finds threads marked before the app started.
	history bool
	// cleanup and trigger replace the fixture's cleanup and trigger YAML.
	cleanup, trigger string
}

func newBuiltinFixture(t *testing.T, workflow string) *builtinFixture {
	return newBuiltinFixtureWith(t, workflow, nil)
}

// newBuiltinFixtureWith lets before set up the source and settings before
// the app starts.
func newBuiltinFixtureWith(t *testing.T, workflow string, before func(*builtinFixture)) *builtinFixture {
	tick := builtinTick
	builtinTick = 50 * time.Millisecond
	t.Cleanup(func() { builtinTick = tick })
	f := &builtinFixture{t: t, fake: slacktest.New(t), home: t.TempDir(), reactions: map[string][]string{}, text: "Release notes\nsecond line"}
	msg := func() pluginapi.Message {
		f.mu.Lock()
		defer f.mu.Unlock()
		rs := []any{}
		for _, name := range []string{"white_check_mark", "wastebasket", "inbox_tray"} {
			if users := f.reactions[name]; len(users) > 0 {
				rs = append(rs, map[string]any{"name": name, "users": users, "count": len(users)})
			}
		}
		m := pluginapi.Message{"ts": builtinRoot, "user": "UBOT", "text": f.text, "reply_count": len(f.replies)}
		if len(f.replies) > 0 {
			m["thread_ts"] = builtinRoot
		}
		if len(rs) > 0 {
			m["reactions"] = rs
		}
		return m
	}
	gone := func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.deleted }
	f.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UBOT"}`)
	}
	f.fake.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
		if gone() {
			fmt.Fprint(w, `{"ok":false,"error":"thread_not_found"}`)
			return
		}
		msgs := []any{msg()}
		f.mu.Lock()
		for _, r := range f.replies {
			msgs = append(msgs, r)
		}
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": msgs})
	}
	f.fake.Overrides["reactions.get"] = func(w http.ResponseWriter, r *http.Request) {
		if gone() {
			fmt.Fprint(w, `{"ok":false,"error":"message_not_found"}`)
			return
		}
		item := msg()
		f.mu.Lock()
		for _, m := range f.replies {
			if m["ts"] == r.URL.Query().Get("timestamp") {
				item = m
			}
		}
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "message", "channel": "CFIXTURE", "message": item})
	}
	f.fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
		uid := r.URL.Query().Get("user")
		if uid == "" {
			uid = "UBOT"
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "user": map[string]any{"id": uid, "profile": map[string]any{"display_name": "Fixture " + uid}}})
	}
	f.fake.Overrides["conversations.history"] = func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		listed := f.history
		f.mu.Unlock()
		if listed && !gone() {
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": []any{msg()}})
			return
		}
		fmt.Fprint(w, `{"ok":true,"messages":[]}`)
	}
	f.fake.Overrides["chat.delete"] = func(w http.ResponseWriter, r *http.Request) {
		if !f.a.Manager.IsSuspended("fixture") {
			t.Error("built-in deletion ran alongside capture")
		}
		r.ParseForm()
		ts := r.FormValue("ts")
		f.mu.Lock()
		if ts == builtinRoot {
			f.deleted = true
		}
		kept := []pluginapi.Message{}
		for _, m := range f.replies {
			if m["ts"] != ts {
				kept = append(kept, m)
			}
		}
		f.replies = kept
		f.deletes++
		f.mu.Unlock()
		fmt.Fprint(w, `{"ok":true,"channel":"CFIXTURE","ts":"`+ts+`"}`)
	}
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-synthetic")
	t.Setenv("SLACK_APP_TOKEN", "xapp-synthetic")
	t.Setenv("WORKFLOW_DELETE_TOKEN", "xoxb-synthetic")
	if before != nil {
		before(f)
	}
	f.writeConfig(workflow)
	var e error
	f.a, e = NewApp(Options{Home: f.home, Host: "127.0.0.1", Mode: "desktop", LaunchToken: "synthetic-launch", HTTP: f.fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(f.a.Close)
	// Record which steps are on before anything is archived, as the app's
	// start does; otherwise a fast first archive races the baseline.
	f.a.reconcileBuiltin()
	if e = f.a.Manager.Reload(); e != nil {
		t.Fatal(e)
	}
	f.waitConnected()
	return f
}

// writeConfig writes the fixture's configuration with workflow settings; it
// does not reload it.
func (f *builtinFixture) writeConfig(workflow string) {
	f.t.Helper()
	trigger, cleanup := f.trigger, f.cleanup
	if trigger == "" {
		trigger = "{reactions: [white_check_mark], match: any, who: any}"
	}
	if cleanup == "" {
		cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}"
	}
	cfg := "workspaces:\n - id: fixture\n   platform: slack\n   team_id: TFIXTURE\n   channels: [CFIXTURE]\n   trigger: " + trigger + "\n   storage: {type: folder, path: archive}\n   export_dir: " + filepath.Join(f.home, "exports") + "\n   cleanup: " + cleanup + "\n"
	if workflow != "" {
		cfg += "   workflow: " + workflow + "\n"
	}
	if e := os.WriteFile(filepath.Join(f.home, "config.yaml"), []byte(cfg), 0600); e != nil {
		f.t.Fatal(e)
	}
}

func (f *builtinFixture) waitConnected() {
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

// react adds or removes a reaction on the root and emits the event.
func (f *builtinFixture) react(name, user string, add bool) {
	f.t.Helper()
	f.mu.Lock()
	users := []string{}
	for _, u := range f.reactions[name] {
		if u != user {
			users = append(users, u)
		}
	}
	if add {
		users = append(users, user)
	}
	f.reactions[name] = users
	f.mu.Unlock()
	kind := "reaction_removed"
	if add {
		kind = "reaction_added"
	}
	f.fake.Emit("TFIXTURE", map[string]any{"type": kind, "user": user, "reaction": name, "item": map[string]any{"type": "message", "channel": "CFIXTURE", "ts": builtinRoot}})
}

// waitRun polls the thread's run state until ok accepts it.
func (f *builtinFixture) waitRun(what string, ok func(*runState) bool) *runState {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r, e := f.a.loadRun("fixture", builtinKey)
		if e != nil {
			f.t.Fatal(e)
		}
		if r != nil && ok(r) {
			return r
		}
		time.Sleep(20 * time.Millisecond)
	}
	r, _ := f.a.loadRun("fixture", builtinKey)
	b, _ := json.Marshal(r)
	f.t.Fatalf("timed out waiting for %s; run: %s", what, b)
	return nil
}

func (f *builtinFixture) waitArchived() {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if snap, _ := readSnapshot(f.a.ctx, f.workspace(), builtinKey); snap != nil && len(snap.Messages) > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatal("thread never archived")
}

func (f *builtinFixture) workspace() pluginapi.Workspace {
	e, _ := f.a.Manager.Entry("fixture")
	return e.Workspace
}

func stepIs(step, status string) func(*runState) bool {
	return func(r *runState) bool { s := r.Steps[step]; return s != nil && s.Status == status }
}

func (f *builtinFixture) exports() []string {
	files := []string{}
	_ = filepath.Walk(filepath.Join(f.home, "exports"), func(p string, info os.FileInfo, e error) error {
		if e == nil && !info.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	return files
}

func (f *builtinFixture) session() func(method, path string, v url.Values) *httptest.ResponseRecorder {
	login := httptest.NewRecorder()
	f.a.ServeHTTP(login, httptest.NewRequest("GET", "http://127.0.0.1/login?token=synthetic-launch", nil))
	cookie := login.Result().Cookies()[0]
	return func(method, path string, v url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, r)
		return w
	}
}

func csrfOf(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no csrf token in page")
	}
	return m[1]
}

// With no workflow settings the built-in mode only archives: every optional
// step, Delete above all, is off by default.
func TestBuiltinDefaultsArchiveOnly(t *testing.T) {
	f := newBuiltinFixture(t, "")
	ws := f.workspace()
	if !ws.Builtin() || ws.WorkflowSteps || ws.Workflow.SaveFile.Enabled || ws.Workflow.Notify.Enabled || ws.Workflow.Delete.Enabled || ws.Workflow.Delete.Undo != config.DefaultUndo {
		t.Fatalf("unexpected defaults: %+v", ws.Workflow)
	}
	f.react("wastebasket", "UOWNER", true)
	f.react("white_check_mark", "UOWNER", true)
	f.waitArchived()
	time.Sleep(300 * time.Millisecond)
	if r, _ := f.a.loadRun("fixture", builtinKey); r != nil {
		t.Fatal("a run was recorded with every step off", r.Steps)
	}
	if f.fake.Calls("chat.delete") != 0 || len(f.exports()) != 0 || len(f.fake.Posts()) != 0 {
		t.Fatal("default workflow did more than archive")
	}
}

// Save thread file and Notify run once per thread; removing and re-adding
// the trigger does not write a second file or notify again.
func TestBuiltinSaveNotifyIdempotent(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md, folder: "{channel}/{yyyy}"}, notify: {enabled: true, reaction: inbox_tray, reply: true}}`)
	f.react("white_check_mark", "UOWNER", true)
	r := f.waitRun("notify done", stepIs(stepNotify, statusDone))
	path := r.Steps[stepSave].Path
	want := filepath.Join(f.home, "exports", "CFIXTURE", "2001")
	if r.Steps[stepSave].Status != statusDone || filepath.Dir(path) != want || !strings.HasSuffix(path, " "+builtinRoot+".md") {
		t.Fatal("file not saved where expected", path)
	}
	b, e := os.ReadFile(path)
	if e != nil || !strings.Contains(string(b), "Release notes") {
		t.Fatal("saved file content", e, string(b))
	}
	var reacted, replied int
	for _, p := range f.fake.Posts() {
		switch p.Method {
		case "reactions.add":
			if p.Body["name"] == "inbox_tray" && p.Body["timestamp"] == builtinRoot && p.Body["channel"] == "CFIXTURE" {
				reacted++
			}
		case "chat.postMessage":
			if p.Body["thread_ts"] == builtinRoot && strings.Contains(fmt.Sprint(p.Body["text"]), "/view/fixture/CFIXTURE/"+builtinRoot) {
				replied++
			}
		}
	}
	if reacted != 1 || replied != 1 {
		t.Fatal("notify", reacted, replied, f.fake.Posts())
	}
	info, _ := os.Stat(path)
	// Re-trigger: remove, then add the reaction again.
	f.react("white_check_mark", "UOWNER", false)
	f.waitRun("trigger gone", func(r *runState) bool { return r.TriggerGone })
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("trigger back", func(r *runState) bool { return !r.TriggerGone })
	time.Sleep(300 * time.Millisecond)
	if files := f.exports(); len(files) != 1 {
		t.Fatal("re-trigger wrote another file", files)
	}
	if again, _ := os.Stat(path); !again.ModTime().Equal(info.ModTime()) {
		t.Fatal("re-trigger rewrote an unchanged file")
	}
	if n := len(f.fake.Posts()); n != 2 {
		t.Fatal("re-trigger notified again", f.fake.Posts())
	}
}

// Delete waits for an owner's approval, holds the undo window (removing the
// approval cancels it), and then deletes with capture suspended.
func TestBuiltinDeleteUndoWindow(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0.05}}`)
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("waiting for approval", func(r *runState) bool {
		s := r.Steps[stepDelete]
		return s != nil && s.Status == statusWaiting && strings.Contains(s.Error, "approval")
	})
	// An approval from someone who is not a cleanup owner does nothing.
	f.react("wastebasket", "UAUTHOR", true)
	time.Sleep(300 * time.Millisecond)
	if r, _ := f.a.loadRun("fixture", builtinKey); r.Steps[stepDelete].Status != statusWaiting {
		t.Fatal("non-owner approval scheduled a delete")
	}
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	f.react("wastebasket", "UOWNER", false) // undo
	r := f.waitRun("cancelled", stepIs(stepDelete, statusWaiting))
	time.Sleep(3500 * time.Millisecond) // past the original window
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("undone delete still ran", r.Steps[stepDelete])
	}
	f.react("wastebasket", "UOWNER", true)
	r = f.waitRun("deleted", stepIs(stepDelete, statusDone))
	if f.deletes != 1 || r.Steps[stepDelete].Deleted != 1 {
		t.Fatal("delete", f.deletes, r.Steps[stepDelete])
	}
	var reason string
	_ = f.a.db.QueryRow("SELECT report FROM cleanup_runs WHERE report LIKE '%Built-in workflow%' OR report LIKE '%\"workspace\":\"fixture\"%' ORDER BY id DESC LIMIT 1").Scan(&reason)
	if reason == "" {
		t.Fatal("delete not recorded in the cleanup log")
	}
	// Later refreshes of the deleted thread never run it again.
	f.react("white_check_mark", "UOWNER", true)
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 1 {
		t.Fatal("deleted thread processed again")
	}
}

// Integrations cannot turn Delete on; turning it on in Rules never deletes
// threads archived before.
func TestBuiltinEnableDeleteSkipsExisting(t *testing.T) {
	f := newBuiltinFixtureWith(t, "", func(f *builtinFixture) { ownerToken(t, f) })
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitArchived()
	send := f.session()
	page := send("GET", "/settings/integrations?workspace=fixture", nil)
	body := page.Body.String()
	for _, want := range []string{"Built-in workflow", "any Slack plan, including Free", "1 · Trigger", "2 · Archive", "3 · Save thread file", "4 · Notify", "5 · Delete from Slack", `id="help-builtin-trigger-`, `id="help-builtin-delete-`, `id="help-builtin-mode-`, "Move archive", "Off: saved threads stay in Slack.", `href="/rules?workspace=fixture"`} {
		if !strings.Contains(body, want) {
			t.Fatal("settings page missing", want)
		}
	}
	csrf := csrfOf(t, body)
	form := url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "mode": {"builtin"}, "builtin_form": {"1"}, "trigger_reactions": {"white_check_mark"}, "match": {"any"}, "who": {"any"}, "channels": {"CFIXTURE"}, "save_format": {"markdown"}, "undo_minutes": {"0"}, "delete_enabled": {"true"}, "action": {"save"}}
	bad := url.Values{}
	for k, v := range form {
		bad[k] = v
	}
	bad["save_folder"] = []string{"../outside"}
	if w := send("POST", "/settings/integrations", bad); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "relative path") {
		t.Fatal("escaping subfolder accepted", w.Code)
	}
	if w := send("POST", "/settings/integrations", form); w.Code != http.StatusSeeOther {
		t.Fatal("save", w.Code, w.Body.String())
	}
	b, _ := os.ReadFile(filepath.Join(f.home, "config.yaml"))
	if !strings.Contains(string(b), "mode: builtin") || !strings.Contains(string(b), "workflow_steps: false") {
		t.Fatal("workflow not saved", string(b))
	}
	if f.workspace().Workflow.Delete.Enabled {
		t.Fatal("Integrations turned Delete on")
	}
	f.waitConnected()
	csrf = csrfOf(t, send("GET", "/rules?workspace=fixture", nil).Body.String())
	if p := send("POST", "/rules?workspace=fixture", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "delete": {"on"}, "consent": {"1"}}).Body.String(); !strings.Contains(p, "Delete is on.") {
		t.Fatal("delete not turned on", visible(p))
	}
	f.waitConnected()
	f.waitRun("baseline", stepIs(stepDelete, statusSkipped))
	// New events for the existing thread do not delete it.
	f.react("wastebasket", "UOWNER", false)
	f.react("wastebasket", "UOWNER", true)
	time.Sleep(500 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("enabling Delete deleted an already archived thread")
	}
	if r, _ := f.a.loadRun("fixture", builtinKey); r.Steps[stepDelete].Status != statusSkipped {
		t.Fatal("baseline lost", r.Steps[stepDelete])
	}
}

// Moving the archive copies and verifies every thread, switches the
// configuration, keeps the old folder and resumes capture on the new one.
func TestBuiltinArchiveMove(t *testing.T) {
	f := newBuiltinFixture(t, "")
	f.react("white_check_mark", "UOWNER", true)
	f.waitArchived()
	old := f.workspace().Storage
	send := f.session()
	csrf := csrfOf(t, send("GET", "/settings/integrations?workspace=fixture", nil).Body.String())
	move := func(dest string) *httptest.ResponseRecorder {
		return send("POST", "/settings/integrations", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"move_archive"}, "archive_path": {dest}})
	}
	busy := filepath.Join(f.home, "busy")
	_ = os.MkdirAll(busy, 0700)
	_ = os.WriteFile(filepath.Join(busy, "keep.txt"), []byte("x"), 0600)
	for _, dest := range []string{"relative/path", filepath.Join(old, "inside"), busy} {
		if w := move(dest); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Archive not moved") {
			t.Fatal("unsafe destination accepted", dest, w.Code)
		}
	}
	dest := filepath.Join(f.home, "moved", "archive")
	w := move(dest)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "moved=1") {
		t.Fatal("move", w.Code, w.Body.String())
	}
	f.waitConnected()
	if got := f.workspace().Storage; got != dest {
		t.Fatal("configuration not switched", got)
	}
	store, e := storage.OpenReader(dest)
	if e != nil {
		t.Fatal(e)
	}
	snap, e := store.Read(f.a.ctx, builtinKey)
	store.Close()
	if e != nil || snap == nil || len(snap.Messages) != 1 {
		t.Fatal("moved thread unreadable", e)
	}
	if _, e := os.Stat(filepath.Join(old, "archive")); e != nil {
		t.Fatal("old archive folder not kept", e)
	}
	entries, _ := os.ReadDir(filepath.Dir(dest))
	for _, en := range entries {
		if strings.Contains(en.Name(), "chatkeeper-move") {
			t.Fatal("staging folder left behind", en.Name())
		}
	}
	notice := send("GET", w.Header().Get("Location"), nil).Body.String()
	if !strings.Contains(notice, "1 threads copied and verified") || !strings.Contains(notice, "was kept") {
		t.Fatal("move notice", notice)
	}
	// Capture resumed on the new folder: a change is archived there.
	f.react("wastebasket", "UAUTHOR", true)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if snap, _ := readSnapshot(f.a.ctx, f.workspace(), builtinKey); snap != nil && strings.Contains(fmt.Sprint(snap.Messages[0]["reactions"]), "wastebasket") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("capture did not resume on the moved archive")
}

func TestBuiltinFolderTemplate(t *testing.T) {
	th := export.Thread{Channel: "CFIXTURE", Messages: []export.Message{{Time: "2026-11-29T10:00:00Z"}}}
	for tmpl, want := range map[string]string{
		"":                       "",
		"{channel}/{yyyy}-{mm}":  filepath.Join("CFIXTURE", "2026-11"),
		"{workspace}/{dd}":       filepath.Join("team", "29"),
		"../escape":              "",
		"/abs":                   "",
		"a/../../b":              "",
		"a/b/c/d/e":              "",
		"odd name*/{channel}":    filepath.Join("odd name_", "CFIXTURE"),
		"..{channel}":            "_CFIXTURE",
		strings.Repeat("x", 201): "",
		"C:\\windows":            "",
		"..\\..\\escape":         "",
	} {
		if got := expandFolder(tmpl, "team", th); got != want {
			t.Errorf("expandFolder(%q) = %q, want %q", tmpl, got, want)
		}
		if got := expandFolder(tmpl, "team", th); got != "" && !filepath.IsLocal(got) {
			t.Errorf("expandFolder(%q) escapes: %q", tmpl, got)
		}
	}
}
