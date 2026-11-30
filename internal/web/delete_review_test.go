//go:build !noslack && !windows

package web

import (
	"context"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Regression tests for the delete-by-default safety review: in each, a
// thread marked before Delete could delete must never be deleted.

// unarm makes the fixture's channel unarmed again, as a new epoch would,
// without changing the epoch.
func (f *builtinFixture) unarm() {
	f.t.Helper()
	if _, e := f.a.db.Exec("UPDATE delete_epochs SET all_armed=0 WHERE workspace='fixture'; DELETE FROM delete_armed WHERE workspace='fixture'"); e != nil {
		f.t.Fatal(e)
	}
}

func (f *builtinFixture) arm() {
	f.t.Helper()
	if _, e := f.a.db.Exec("INSERT OR IGNORE INTO delete_armed(workspace,channel,armed_at) VALUES('fixture','CFIXTURE',1)"); e != nil {
		f.t.Fatal(e)
	}
}

// setReactions changes the source's reactions without a live event.
func (f *builtinFixture) setReactions(names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = map[string][]string{}
	for _, n := range names {
		f.reactions[n] = []string{"UOWNER"}
	}
}

func (f *builtinFixture) baselined() bool {
	f.t.Helper()
	base, e := f.a.hasBaseline("fixture", builtinKey)
	if e != nil {
		f.t.Fatal(e)
	}
	return base
}

func (f *builtinFixture) waitArmed() {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture' AND channel='CFIXTURE'").Scan(&n)
		if n == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatal("channel never armed")
}

// P1: the baseline row goes only together with the kept run. A crash
// after the row was read and before the run was stored leaves the row, so
// once the channel is armed the thread is still kept.
func TestBaselineSurvivesCrashBeforeRunSaved(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 60}}`)
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	// From here capture is paused, so only this test touches the baseline:
	// the thread counts as first archived before its channel armed.
	resume, e := f.a.Manager.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer resume()
	f.unarm()
	if _, e := f.a.db.Exec("INSERT INTO delete_baseline(workspace,channel,root,at) VALUES('fixture','CFIXTURE',?,1)", builtinRoot); e != nil {
		t.Fatal(e)
	}
	// The run cannot be stored: the process "crashes" before it is.
	if _, e := f.a.db.Exec(`CREATE TRIGGER crash_ins BEFORE INSERT ON builtin_workflow_runs BEGIN SELECT RAISE(ABORT,'crash'); END;
		CREATE TRIGGER crash_upd BEFORE UPDATE ON builtin_workflow_runs BEGIN SELECT RAISE(ABORT,'crash'); END;`); e != nil {
		t.Fatal(e)
	}
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	if !f.baselined() {
		t.Fatal("baseline lost although the kept run was never stored")
	}
	if _, e := f.a.db.Exec("DROP TRIGGER crash_ins; DROP TRIGGER crash_upd"); e != nil {
		t.Fatal(e)
	}
	// After the restart the channel is armed by its complete scan.
	f.arm()
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	r, _ := f.a.loadRun("fixture", builtinKey)
	if r == nil || r.Steps[stepDelete] == nil || r.Steps[stepDelete].Status != statusSkipped || r.Steps[stepDelete].Error != keptBefore {
		t.Fatal("thread marked before the epoch not kept", r.Steps[stepDelete])
	}
	if f.baselined() {
		t.Fatal("baseline not removed with the kept run")
	}
}

// P1: the due refresh can put the thread in the baseline (its channel is
// unarmed again); the last check before the delete sees it.
func TestDueDeleteRechecksBaseline(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 60}}`)
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	r := f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	// Due now, and the channel unarmed again: the due refresh (and only it)
	// puts the thread in the baseline.
	r.Steps[stepDelete].Due = time.Now().Unix()
	if e := f.a.saveRun("fixture", builtinKey, r, time.Now()); e != nil {
		t.Fatal(e)
	}
	f.unarm()
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	r = f.waitRun("kept", stepIs(stepDelete, statusSkipped))
	if r.Steps[stepDelete].Error != keptBefore {
		t.Fatal("reason", r.Steps[stepDelete])
	}
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("deleted although the due refresh baselined the thread")
	}
}

// P1: a pending delete from an older epoch is called off (and its marker
// removed); it never runs under the new one.
func TestPendingDeleteOlderEpochCancelled(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`)
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	if _, e := f.a.db.Exec("UPDATE delete_epochs SET id='newer' WHERE workspace='fixture'"); e != nil {
		t.Fatal(e)
	}
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	r, _ := f.a.loadRun("fixture", builtinKey)
	if s := r.Steps[stepDelete]; s.Status != statusSkipped || s.Error != keptRule || s.Marked {
		t.Fatal("older-epoch delete still pending", s)
	}
	if f.posts("reactions.remove", "hourglass_flowing_sand") != 1 {
		t.Fatal("marker left", f.fake.Posts())
	}
	// And the guard refuses a delete scheduled under another epoch.
	if e := f.a.deleteAllowedNow(f.workspace(), builtinKey, "older", ""); e == nil {
		t.Fatal("delete allowed under another epoch")
	}
}

// P1: with approval anywhere in the thread, a change of capture view
// (polling to live events) starts a new epoch: channels armed by polling
// never had their replies' reactions read.
func TestCaptureViewChangeStartsEpoch(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0, in_thread: true}}`)
	f.waitArmed()
	ws := f.workspace()
	epoch := func() (id, view string) {
		_ = f.a.db.QueryRow("SELECT id, view FROM delete_epochs WHERE workspace='fixture'").Scan(&id, &view)
		return
	}
	if _, view := epoch(); view != core.ViewThreads {
		t.Fatal("live capture did not record its view", view)
	}
	// As if the channel had been armed by polling.
	if _, e := f.a.db.Exec("UPDATE delete_epochs SET view=? WHERE workspace='fixture'", core.ViewRoots); e != nil {
		t.Fatal(e)
	}
	old, _ := epoch()
	f.a.deleteView(ws, core.ViewThreads)
	id, view := epoch()
	var armed int
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture'").Scan(&armed)
	if id == old || view != core.ViewThreads || armed != 0 {
		t.Fatal("view change kept the polling epoch armed", id, old, view, armed)
	}
	// A scan under the other view arms nothing.
	f.a.deleteScanned(ws, "CFIXTURE", core.ViewRoots, core.Scan{RepliesRead: true})
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture'").Scan(&armed)
	if armed != 0 {
		t.Fatal("a polling scan armed a live-events epoch")
	}
}

// Without in_thread only first-message reactions count, which both views
// see: a view change is recorded and nothing is unarmed.
func TestCaptureViewChangeRootOnly(t *testing.T) {
	var armed int
	g := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	g.waitArmed()
	if _, e := g.a.db.Exec("UPDATE delete_epochs SET view=? WHERE workspace='fixture'", core.ViewRoots); e != nil {
		t.Fatal(e)
	}
	g.a.deleteView(g.workspace(), core.ViewThreads)
	_ = g.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture'").Scan(&armed)
	if armed != 1 {
		t.Fatal("a view change unarmed a root-only rule")
	}
}

// P1, end to end: a reply reaction made while ChatKeeper polled (armed
// under polling) is found when live events start, and the thread is kept.
func TestReplyReactionBeforeLiveEventsKept(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0, in_thread: true}}`, func(f *builtinFixture) {
		f.history = true
	})
	f.waitArmed()
	if _, e := f.a.db.Exec("UPDATE delete_epochs SET view=? WHERE workspace='fixture'", core.ViewRoots); e != nil {
		t.Fatal(e)
	}
	// Marked on a reply while only polling ran: never seen.
	f.mu.Lock()
	f.replies = []pluginapi.Message{{"ts": builtinReply, "thread_ts": builtinRoot, "user": "UBOT", "text": "reply", "reactions": []any{
		map[string]any{"name": "white_check_mark", "users": []string{"UOWNER"}, "count": 1},
		map[string]any{"name": "wastebasket", "users": []string{"UOWNER"}, "count": 1}}}}
	f.mu.Unlock()
	// Live events start: the runtime reports its view, then a full pass
	// reads reply reactions.
	f.a.Manager.CheckNow(context.Background(), "fixture")
	r := f.waitRun("kept", stepIs(stepDelete, statusSkipped))
	if r.Steps[stepDelete].Error != keptBefore {
		t.Fatal("reason", r.Steps[stepDelete])
	}
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("a reply reaction made before live events deleted an old thread")
	}
}

// P1: a baselined thread with gaps keeps its baseline until it is stored
// whole: the missing message may carry an old approval.
func TestBaselineKeptWhileGapped(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	f.waitArmed()
	f.setReactions("white_check_mark")
	snap, e := f.a.Manager.ArchiveNow(context.Background(), "fixture", builtinKey)
	if e != nil || snap == nil {
		t.Fatal(e)
	}
	f.waitRun("waiting for approval", stepIs(stepDelete, statusWaiting))
	// The thread was first archived before its channel armed.
	f.unarm()
	if _, e := f.a.db.Exec("INSERT INTO delete_baseline(workspace,channel,root,at) VALUES('fixture','CFIXTURE',?,1)", builtinRoot); e != nil {
		t.Fatal(e)
	}
	ws := f.workspace()
	store, e := storage.Open(ws.Storage)
	if e != nil {
		t.Fatal(e)
	}
	gapped := *snap
	gapped.Manifest.Gaps = []pluginapi.Gap{{Kind: "message", ID: builtinReply, Reason: "not readable"}}
	if gapped, e = storage.Prepare(gapped); e != nil {
		t.Fatal(e)
	}
	if _, e := store.Save(context.Background(), builtinKey, gapped); e != nil {
		t.Fatal(e)
	}
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	if !f.baselined() {
		t.Fatal("baseline consumed while the thread has gaps")
	}
	// Repaired: the approval was on the missing message all along.
	whole := *snap
	whole.Manifest.Gaps = nil
	whole.Messages = append([]pluginapi.Message{}, snap.Messages...)
	root := pluginapi.Message{}
	for k, v := range whole.Messages[0] {
		root[k] = v
	}
	root["reactions"] = []any{
		map[string]any{"name": "white_check_mark", "users": []string{"UOWNER"}, "count": 1},
		map[string]any{"name": "wastebasket", "users": []string{"UOWNER"}, "count": 1}}
	whole.Messages[0] = root
	if whole, e = storage.Prepare(whole); e != nil {
		t.Fatal(e)
	}
	if _, e := store.Save(context.Background(), builtinKey, whole); e != nil {
		t.Fatal(e)
	}
	_ = store.Close()
	f.arm()
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	r, _ := f.a.loadRun("fixture", builtinKey)
	if r == nil || r.Steps[stepDelete] == nil || r.Steps[stepDelete].Error != keptBefore {
		t.Fatal("repaired thread not kept", r)
	}
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("a repaired thread marked before the epoch was deleted")
	}
}

// P1: a failed delete waiting for its retry still counts toward the brake,
// and the brake's decision applies to it.
func TestBrakeCountsRetries(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	now := time.Now()
	other := pluginapi.Key{Channel: "CFIXTURE", RootTS: "1000000000.000009"}
	retry := &runState{Steps: map[string]*stepState{stepDelete: {Status: statusFailed, Attempts: 1, Due: now.Add(time.Hour).Unix(), Error: "rate limited"}}}
	if e := f.a.saveRun("fixture", other, retry, now); e != nil {
		t.Fatal(e)
	}
	if n, e := f.a.queuedDeletes("fixture", builtinKey); e != nil || n != 1 {
		t.Fatal("a delete awaiting retry is not counted", n, e)
	}
	final := &runState{Steps: map[string]*stepState{stepDelete: {Status: statusFailed, Attempts: 5, Final: true}}}
	if e := f.a.saveRun("fixture", pluginapi.Key{Channel: "CFIXTURE", RootTS: "1000000000.000010"}, final, now); e != nil {
		t.Fatal(e)
	}
	if n, _ := f.a.queuedDeletes("fixture", builtinKey); n != 1 {
		t.Fatal("a delete that waits for the reaction again is counted", n)
	}
	if n, e := f.a.decideBrake(context.Background(), "fixture", brakeKeep); e != nil || n != 1 {
		t.Fatal("keep them all skipped the retry", n, e)
	}
	if r, _ := f.a.loadRun("fixture", other); r.Steps[stepDelete].Status != statusSkipped || r.Steps[stepDelete].Error != keptAll {
		t.Fatal("retry not kept", r.Steps[stepDelete])
	}
}

// P2: turning Delete off calls off pending deletes and removes their
// markers.
func TestDeleteOffRemovesMarkers(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`)
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	f.writeConfig(`{delete: {enabled: false, undo_minutes: 60, marker: hourglass_flowing_sand}}`)
	if e := f.a.Manager.Reload(); e != nil {
		t.Fatal(e)
	}
	f.a.reconcileBuiltin()
	r, _ := f.a.loadRun("fixture", builtinKey)
	if s := r.Steps[stepDelete]; s.Status != statusSkipped || s.Error != keptOff || s.Marked {
		t.Fatal("pending delete survived Delete off", s)
	}
	if f.posts("reactions.remove", "hourglass_flowing_sand") != 1 {
		t.Fatal("marker left after Delete was turned off", f.fake.Posts())
	}
}
