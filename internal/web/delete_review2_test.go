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

// Regression tests for the second delete-by-default safety review.

func (f *builtinFixture) epochNow() (id, view string, all bool, armed int) {
	f.t.Helper()
	_ = f.a.db.QueryRow("SELECT id, view, all_armed FROM delete_epochs WHERE workspace='fixture'").Scan(&id, &view, &all)
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture'").Scan(&armed)
	return
}

// legacyEpoch makes the stored epoch look like one from before capture
// views were recorded (migration 009): armed, view unknown.
func (f *builtinFixture) legacyEpoch(all bool) {
	f.t.Helper()
	q := "UPDATE delete_epochs SET view='' WHERE workspace='fixture'"
	if all {
		q = "UPDATE delete_epochs SET view='', all_armed=1 WHERE workspace='fixture'"
	}
	if _, e := f.a.db.Exec(q); e != nil {
		f.t.Fatal(e)
	}
}

// P1: an armed epoch whose view is unknown is never adopted by a capture
// view, not even a root-only rule's: a fresh epoch starts, every channel is
// unarmed, and the next complete scan baselines what it archives.
func TestUnknownViewArmedEpochStartsFresh(t *testing.T) {
	for _, tc := range []struct {
		name, cfg, view string
		all             bool
	}{
		{"in-thread live, channel armed", `{delete: {enabled: true, undo_minutes: 0, in_thread: true}}`, core.ViewThreads, false},
		{"in-thread live, all armed", `{delete: {enabled: true, undo_minutes: 0, in_thread: true}}`, core.ViewThreads, true},
		{"root-only polling, all armed", `{delete: {enabled: true, undo_minutes: 0}}`, core.ViewRoots, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuiltinFixture(t, tc.cfg)
			f.waitArmed()
			resume, e := f.a.Manager.SuspendCapture("fixture")
			if e != nil {
				t.Fatal(e)
			}
			defer resume()
			f.legacyEpoch(tc.all)
			old, _, _, _ := f.epochNow()
			f.a.deleteView(f.workspace(), tc.view)
			id, view, all, armed := f.epochNow()
			if id == old || view != tc.view || all || armed != 0 {
				t.Fatal("unknown view adopted while armed", id == old, view, all, armed)
			}
		})
	}
}

// P1: the same through the scan-complete path, which runs without a
// preceding view report when the runtime was already running.
func TestUnknownViewArmedEpochScanArmsNothing(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0, in_thread: true}}`)
	f.waitArmed()
	resume, e := f.a.Manager.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer resume()
	f.legacyEpoch(true)
	old, _, _, _ := f.epochNow()
	f.a.deleteScanned(f.workspace(), "", core.ViewThreads, core.Scan{RepliesRead: true})
	id, _, all, armed := f.epochNow()
	if id == old || all || armed != 0 {
		t.Fatal("a scan armed an epoch of unknown view", id == old, all, armed)
	}
}

// A fresh epoch (nothing armed yet) records the first view it sees and is
// armed by its complete scan, as before.
func TestUnknownViewFreshEpochRecordsView(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0, in_thread: true}}`)
	f.waitArmed()
	resume, e := f.a.Manager.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer resume()
	f.unarm()
	f.legacyEpoch(false)
	old, _, _, _ := f.epochNow()
	f.a.deleteView(f.workspace(), core.ViewThreads)
	f.a.deleteScanned(f.workspace(), "CFIXTURE", core.ViewThreads, core.Scan{RepliesRead: true})
	id, view, _, armed := f.epochNow()
	if id != old || view != core.ViewThreads || armed != 1 {
		t.Fatal("fresh epoch", id == old, view, armed)
	}
}

// P1, end to end: a reply reaction made while an install of unknown view
// (upgraded, armed) polled is found when live events start; the thread is
// kept.
func TestReplyReactionUnknownViewKept(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0, in_thread: true}}`, func(f *builtinFixture) {
		f.history = true
	})
	f.waitArmed()
	f.legacyEpoch(true)
	f.mu.Lock()
	f.replies = []pluginapi.Message{{"ts": builtinReply, "thread_ts": builtinRoot, "user": "UBOT", "text": "reply", "reactions": []any{
		map[string]any{"name": "white_check_mark", "users": []string{"UOWNER"}, "count": 1},
		map[string]any{"name": "wastebasket", "users": []string{"UOWNER"}, "count": 1}}}}
	f.mu.Unlock()
	f.a.Manager.CheckNow(context.Background(), "fixture")
	r := f.waitRun("kept", stepIs(stepDelete, statusSkipped))
	if r.Steps[stepDelete].Error != keptBefore {
		t.Fatal("reason", r.Steps[stepDelete])
	}
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("a reply reaction made before the upgrade deleted an old thread")
	}
}

// P1, concurrency: a worker that read a complete, unapproved snapshot must
// not consume a baseline that a rescan refreshed meanwhile with an old
// approval it saw. The rescan runs between the worker's snapshot read and
// its save; then a second worker processes the rescan's archive.
func TestStaleSnapshotCannotConsumeRefreshedBaseline(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	f.waitArmed()
	f.setReactions("white_check_mark")
	snap, e := f.a.Manager.ArchiveNow(context.Background(), "fixture", builtinKey)
	if e != nil || snap == nil {
		t.Fatal(e)
	}
	f.waitRun("waiting for approval", stepIs(stepDelete, statusWaiting))
	resume, e := f.a.Manager.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer resume()
	// A new epoch: the channel is unarmed and the thread is in the
	// baseline (complete, not approved).
	f.unarm()
	f.a.deleteArchived("fixture", builtinKey)
	if !f.baselined() {
		t.Fatal("setup: not baselined")
	}
	approvedSnap := *snap
	approvedSnap.Messages = append([]pluginapi.Message{}, snap.Messages...)
	root := pluginapi.Message{}
	for k, v := range approvedSnap.Messages[0] {
		root[k] = v
	}
	root["reactions"] = []any{
		map[string]any{"name": "white_check_mark", "users": []string{"UOWNER"}, "count": 1},
		map[string]any{"name": "wastebasket", "users": []string{"UOWNER"}, "count": 1}}
	approvedSnap.Messages[0] = root
	if approvedSnap, e = storage.Prepare(approvedSnap); e != nil {
		t.Fatal(e)
	}
	rescanned := false
	f.a.builtin.afterSnapshot = func(pluginapi.Key) {
		if rescanned {
			return
		}
		rescanned = true
		// The concurrent rescan: it stores the thread with the old
		// approval it now sees, records it, then completes and arms.
		store, e := storage.Open(f.workspace().Storage)
		if e != nil {
			t.Fatal(e)
		}
		if _, e := store.Save(context.Background(), builtinKey, approvedSnap); e != nil {
			t.Fatal(e)
		}
		_ = store.Close()
		f.a.deleteArchived("fixture", builtinKey)
		f.a.deleteScanned(f.workspace(), "CFIXTURE", core.ViewThreads, core.Scan{RepliesRead: true})
	}
	// Worker 1 read the old snapshot before the rescan.
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	if !rescanned {
		t.Fatal("setup: rescan hook never ran")
	}
	if !f.baselined() {
		t.Fatal("a stale snapshot erased the baseline the rescan refreshed")
	}
	// Worker 2 processes the rescan's archive.
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	r, _ := f.a.loadRun("fixture", builtinKey)
	if r == nil || r.Steps[stepDelete] == nil || r.Steps[stepDelete].Status != statusSkipped || r.Steps[stepDelete].Error != keptBefore {
		t.Fatal("thread approved before the epoch not kept", r.Steps[stepDelete])
	}
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("deleted a thread approved before the epoch")
	}
}
