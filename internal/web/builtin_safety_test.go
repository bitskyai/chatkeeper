//go:build !noslack && !windows

package web

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

const builtinReply = "1000000000.000002"

func (f *builtinFixture) posts(method, name string) int {
	n := 0
	for _, p := range f.fake.Posts() {
		if p.Method == method && (name == "" || p.Body["name"] == name) {
			n++
		}
	}
	return n
}

func (f *builtinFixture) post(v url.Values) *http.Response {
	f.t.Helper()
	send := f.session()
	page := send("GET", "/workflow?workspace=fixture", nil)
	v.Set("csrf", csrfOf(f.t, page.Body.String()))
	v.Set("workspace", "fixture")
	path := "/workflow/run"
	if strings.HasPrefix(v.Get("action"), "brake_") {
		path = "/workflow/brake"
		v.Set("action", strings.TrimPrefix(v.Get("action"), "brake_"))
	} else {
		v.Set("action", strings.TrimPrefix(v.Get("action"), "run_"))
	}
	return send("POST", path, v).Result()
}

func ownerReaction(name string) []any {
	return []any{map[string]any{"name": name, "users": []string{"UOWNER"}, "count": 1}}
}

// Gate 8: a thread an owner marked before delete was turned on is found by
// the initial scan and saved. Nothing ChatKeeper saw dates its reaction, so
// it is never deleted on its own, not even when the reaction is added
// again: a person decides.
func TestBuiltinBaselineInitialScan(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.history = true
		f.reactions["white_check_mark"] = []string{"UOWNER"}
		f.reactions["wastebasket"] = []string{"UOWNER"}
	})
	held := func(r *runState) bool {
		s := r.Steps[stepDelete]
		return s != nil && (s.Status == statusConfirm && s.Error == askReason || s.Status == statusSkipped && s.Error == skippedBefore)
	}
	// Capture starts with the app, so the initial scan may archive the
	// thread before the step reconcile runs (then the step is skipped);
	// otherwise nothing dates the reaction and a person is asked.
	r := f.waitRun("held", held)
	notified := r.Steps[stepDelete].Status == statusConfirm
	var armed int
	deadline := time.Now().Add(10 * time.Second)
	for armed == 0 && time.Now().Before(deadline) {
		_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture' AND channel='CFIXTURE'").Scan(&armed)
		time.Sleep(20 * time.Millisecond)
	}
	if armed != 1 {
		t.Fatal("channel never armed after its complete scan")
	}
	f.react("wastebasket", "UOWNER", false)
	f.react("wastebasket", "UOWNER", true)
	time.Sleep(500 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("a thread marked before delete was turned on was deleted")
	}
	if n := f.posts("reactions.add", "inbox_tray"); notified != (n == 1) || n > 1 {
		t.Fatal("saved mark", notified, n)
	}
	if r, _ := f.a.loadRun("fixture", builtinKey); !held(r) {
		t.Fatal("no longer held back", r.Steps[stepDelete])
	}
}

// Changing the rule (here the approval reaction) starts a new epoch: the
// channel must be read again before reactions delete.
func TestDeleteEpochRuleChange(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	ws := f.workspace()
	if _, _, e := f.a.syncEpoch(ws); e != nil {
		t.Fatal(e)
	}
	f.a.deleteScanned(ws, "CFIXTURE", core.ViewThreads, core.Scan{RepliesRead: true})
	f.a.deleteArchived("fixture", builtinKey)
	if base, _ := f.a.hasBaseline("fixture", builtinKey); base {
		t.Fatal("an armed channel recorded a baseline")
	}
	changed := ws
	approval := *ws.Cleanup.Approval
	approval.Reactions = []string{"x"}
	changed.Cleanup.Approval = &approval
	if _, _, e := f.a.syncEpoch(changed); e != nil {
		t.Fatal(e)
	}
	var armed int
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture'").Scan(&armed)
	if armed != 0 {
		t.Fatal("a rule change kept channels armed")
	}
	// A runtime still running the old rule arms nothing.
	f.a.deleteScanned(changed, "CFIXTURE", core.ViewThreads, core.Scan{RepliesRead: true})
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture'").Scan(&armed)
	if armed != 0 {
		t.Fatal("a scan under another rule armed the channel")
	}
	// Turning Delete off drops the epoch.
	off := ws
	off.Workflow.Delete.Enabled = false
	if _, _, e := f.a.syncEpoch(off); e != nil {
		t.Fatal(e)
	}
	var n int
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_epochs WHERE workspace='fixture'").Scan(&n)
	if n != 0 {
		t.Fatal("epoch kept with Delete off")
	}
}

// Gate 12: with in_thread an owner's approval on a reply counts; without it
// only the root does.
func TestBuiltinApprovalInThread(t *testing.T) {
	for _, inThread := range []bool{true, false} {
		t.Run(fmt.Sprint(inThread), func(t *testing.T) {
			f := newBuiltinFixtureWith(t, fmt.Sprintf(`{delete: {enabled: true, undo_minutes: 0, in_thread: %t}}`, inThread), func(f *builtinFixture) {
				f.replies = []pluginapi.Message{{"ts": builtinReply, "thread_ts": builtinRoot, "user": "UBOT", "text": "reply", "reactions": ownerReaction("wastebasket")}}
			})
			f.react("white_check_mark", "UAUTHOR", true)
			if !inThread {
				f.waitRun("waiting", func(r *runState) bool {
					s := r.Steps[stepDelete]
					return s != nil && s.Status == statusWaiting && strings.Contains(s.Error, "approval")
				})
				time.Sleep(300 * time.Millisecond)
				if f.fake.Calls("chat.delete") != 0 {
					t.Fatal("reply approval deleted without in_thread")
				}
				return
			}
			r := f.waitRun("deleted", stepIs(stepDelete, statusDone))
			if f.deletes != 2 || r.Steps[stepDelete].Deleted != 2 {
				t.Fatal("thread not deleted whole", f.deletes, r.Steps[stepDelete])
			}
		})
	}
}

// All or nothing: one message the credential cannot delete keeps the whole
// thread, with the reason in plain words, and nothing is deleted.
func TestBuiltinKeptWhole(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.replies = []pluginapi.Message{{"ts": builtinReply, "thread_ts": builtinRoot, "user": "UAUTHOR", "text": "someone else"}}
	})
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	r := f.waitRun("kept", stepIs(stepDelete, statusSkipped))
	if e := r.Steps[stepDelete].Error; !strings.HasPrefix(e, "kept: 1 of 2 messages (from 1 person) can't be deleted") {
		t.Fatal("reason", e)
	}
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("part of a thread was deleted")
	}
}

// Gate 10: more threads queued than the brake allows pause every delete
// until a person decides; Delete them lets them through every gate, Keep
// them all keeps them.
func TestBuiltinBrake(t *testing.T) {
	limit := deleteBrakeLimit
	deleteBrakeLimit = 0
	t.Cleanup(func() { deleteBrakeLimit = limit })
	for _, decision := range []string{"brake_delete", "brake_keep"} {
		t.Run(decision, func(t *testing.T) {
			f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
			f.react("white_check_mark", "UOWNER", true)
			f.react("wastebasket", "UOWNER", true)
			f.waitRun("held", stepIs(stepDelete, statusHeld))
			body := f.session()("GET", "/", nil).Body.String()
			for _, want := range []string{"1 thread is queued for deletion.", `value="delete">Delete them`, `value="keep">Keep them all`} {
				if !strings.Contains(body, want) {
					t.Fatal("brake decision missing", want)
				}
			}
			time.Sleep(300 * time.Millisecond)
			if f.fake.Calls("chat.delete") != 0 {
				t.Fatal("deleted past the brake")
			}
			if res := f.post(url.Values{"action": {decision}}); res.StatusCode != http.StatusSeeOther {
				t.Fatal("decision", res.StatusCode)
			}
			if tripped, _ := f.a.brake("fixture"); tripped {
				t.Fatal("brake still on after the decision")
			}
			if decision == "brake_delete" {
				f.waitRun("deleted", stepIs(stepDelete, statusDone))
				return
			}
			r := f.waitRun("kept", stepIs(stepDelete, statusSkipped))
			time.Sleep(300 * time.Millisecond)
			if r.Steps[stepDelete].Error != keptAll || f.fake.Calls("chat.delete") != 0 {
				t.Fatal("keep them all", r.Steps[stepDelete])
			}
		})
	}
}

// Gate 11 and the per-thread actions: the marker shows during the undo
// window; Keep keeps the thread and removes it; Delete now deletes at once.
func TestBuiltinMarkerKeepDeleteNow(t *testing.T) {
	for _, action := range []string{"run_keep", "run_delete_now"} {
		t.Run(action, func(t *testing.T) {
			f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`)
			f.react("white_check_mark", "UOWNER", true)
			f.react("wastebasket", "UOWNER", true)
			r := f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
			if !r.Steps[stepDelete].Marked || f.posts("reactions.add", "hourglass_flowing_sand") != 1 {
				t.Fatal("marker not shown", r.Steps[stepDelete], f.fake.Posts())
			}
			body := f.session()("GET", "/workflow?workspace=fixture", nil).Body.String()
			if !strings.Contains(body, `value="keep">Keep in Slack`) {
				t.Fatal("pending row has no actions")
			}
			res := f.post(url.Values{"action": {action}, "channel": {"CFIXTURE"}, "root": {builtinRoot}})
			if res.StatusCode != http.StatusSeeOther {
				t.Fatal(action, res.StatusCode)
			}
			if action == "run_delete_now" {
				r = f.waitRun("deleted", stepIs(stepDelete, statusDone))
				if f.deletes != 1 || r.Steps[stepDelete].Deleted != 1 {
					t.Fatal("delete now", f.deletes, r.Steps[stepDelete])
				}
				return
			}
			r = f.waitRun("kept", stepIs(stepDelete, statusSkipped))
			if r.Steps[stepDelete].Error != keptOne || f.posts("reactions.remove", "hourglass_flowing_sand") != 1 {
				t.Fatal("keep", r.Steps[stepDelete], f.fake.Posts())
			}
			if res := f.post(url.Values{"action": {"run_delete_now"}, "channel": {"CFIXTURE"}, "root": {builtinRoot}}); res.StatusCode != http.StatusConflict {
				t.Fatal("a kept thread can be deleted now", res.StatusCode)
			}
			time.Sleep(300 * time.Millisecond)
			if f.fake.Calls("chat.delete") != 0 {
				t.Fatal("kept thread deleted")
			}
		})
	}
}

// Removing the reaction during the window removes the marker too.
func TestBuiltinMarkerRemovedOnUndo(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`)
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	f.react("wastebasket", "UOWNER", false)
	r := f.waitRun("cancelled", stepIs(stepDelete, statusWaiting))
	if r.Steps[stepDelete].Marked || f.posts("reactions.remove", "hourglass_flowing_sand") != 1 {
		t.Fatal("marker left after undo", r.Steps[stepDelete], f.fake.Posts())
	}
}

// Crash safety (6.3 step 12): ChatKeeper stops after the thread is saved and
// before its window ends; after a restart the delete happens exactly once.
func TestBuiltinDeleteSurvivesRestart(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0.03}}`)
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	r := f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	f.a.Close()
	for time.Now().Unix() <= r.Steps[stepDelete].Due {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("deleted while stopped")
	}
	a, e := NewApp(Options{Home: f.home, Host: "127.0.0.1", Mode: "desktop", LaunchToken: "synthetic-launch", HTTP: f.fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(a.Close)
	f.a = a
	if e = a.Manager.Reload(); e != nil {
		t.Fatal(e)
	}
	r = f.waitRun("deleted after restart", stepIs(stepDelete, statusDone))
	time.Sleep(time.Second)
	if f.fake.Calls("chat.delete") != 1 || f.deletes != 1 || r.Steps[stepDelete].Deleted != 1 {
		t.Fatal("not deleted exactly once", f.fake.Calls("chat.delete"), r.Steps[stepDelete])
	}
}

// Migration 008: an install that already deleted keeps deleting new
// reactions without a fresh baseline; others start unarmed.
func TestMigrationDeleteBrake(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "state")
	if e := os.MkdirAll(dir, 0o700); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", filepath.Join(dir, "app.db"))
	if e != nil {
		t.Fatal(e)
	}
	names, _ := migrations.ReadDir("migrations")
	for _, n := range names[:7] {
		b, _ := migrations.ReadFile("migrations/" + n.Name())
		if _, e := db.Exec(string(b)); e != nil {
			t.Fatal(n.Name(), e)
		}
	}
	if _, e := db.Exec("PRAGMA user_version=7; INSERT INTO builtin_workflow_steps(workspace,step,enabled_at) VALUES('old','delete',5),('old','save_file',5),('other','notify',5)"); e != nil {
		t.Fatal(e)
	}
	_ = db.Close()
	db, e = openState(home)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var version, n int
	var sig string
	var all bool
	_ = db.QueryRow("PRAGMA user_version").Scan(&version)
	if version != len(names) || len(names) < 8 {
		t.Fatal("version", version)
	}
	if e := db.QueryRow("SELECT signature, all_armed FROM delete_epochs WHERE workspace='old'").Scan(&sig, &all); e != nil || sig != "" || !all {
		t.Fatal("legacy epoch", e, sig, all)
	}
	_ = db.QueryRow("SELECT count(*) FROM delete_epochs").Scan(&n)
	if n != 1 {
		t.Fatal("epochs for installs that never deleted", n)
	}
	for _, table := range []string{"delete_armed", "delete_baseline", "delete_brake"} {
		if _, e := db.Exec("SELECT count(*) FROM " + table); e != nil {
			t.Fatal(table, e)
		}
	}
}
