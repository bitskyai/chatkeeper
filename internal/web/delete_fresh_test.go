//go:build !noslack && !windows

package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A thread marked while its channel is still being read under a new delete
// rule (the minutes after Delete is turned on or the rule is edited). One
// the platform's own order shows was posted after the rule began is deleted
// like any other; one the workflow saw approved before the rule began is
// kept; one marked before the rule is never deleted, whatever the clocks
// say; any other waits for a person.

// tsAt is a first-message id dated t by the fake source.
func tsAt(t time.Time) string { return fmt.Sprintf("%d.000001", t.Unix()) }

const (
	freshWorkflow = `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 1, marker: hourglass_flowing_sand}}`
	// As the browser setup writes it: no minimum age.
	freshCleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}"
)

func (f *builtinFixture) key() pluginapi.Key {
	return pluginapi.Key{Channel: "CFIXTURE", RootTS: f.root}
}

// waitHead waits until the channel's newest message is stored with the
// current epoch, and returns it.
func (f *builtinFixture) waitHead() int64 {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var at int64
		if f.a.db.QueryRow("SELECT h.newest FROM delete_heads h JOIN delete_epochs e ON e.workspace=h.workspace AND e.id=h.epoch WHERE h.workspace='fixture' AND h.channel='CFIXTURE'").Scan(&at) == nil {
			return at
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatal("the channel's newest message was never read for the epoch")
	return 0
}

// waitRunOf is waitRun for the fixture's own first message.
func (f *builtinFixture) waitRunOf(what string, ok func(*runState) bool) *runState {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var r *runState
	for time.Now().Before(deadline) {
		var e error
		if r, e = f.a.loadRun("fixture", f.key()); e != nil {
			f.t.Fatal(e)
		}
		if r != nil && ok(r) {
			return r
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatalf("timed out waiting for %s; run: %+v", what, r)
	return nil
}

// mark is what a person does to have a thread saved and deleted: the
// trigger and the owner's approval, each reported by a live event.
func (f *builtinFixture) mark() {
	f.react("wastebasket", "UOWNER", true)
	f.react("white_check_mark", "UOWNER", true)
}

// quiet fails if anything was deleted, now or a little later.
func (f *builtinFixture) quiet(what string) {
	f.t.Helper()
	time.Sleep(400 * time.Millisecond)
	if n := f.fake.Calls("chat.delete"); n != 0 {
		f.t.Fatalf("%s: %d delete calls", what, n)
	}
}

// The bug (#125): Delete is on, the channel has not been read completely
// yet, and a thread posted after that is marked. It is saved, gets its saved
// mark, and is deleted after the undo window of at least 60 seconds and not
// a moment earlier, while its channel is still unread. Nothing here depends
// on a clock: the thread's date is minutes behind or ahead of this
// computer's and the result is the same.
func TestThreadPostedAfterRuleDeletedAfterUndoWindow(t *testing.T) {
	for name, skew := range map[string]time.Duration{"platform clock 7 minutes behind": -7 * time.Minute, "clocks agree": -time.Second, "platform clock 7 minutes ahead": 7 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			f := newBuiltinFixtureWith(t, freshWorkflow, func(f *builtinFixture) {
				f.cleanup = freshCleanup
				f.root = tsAt(time.Now().Add(skew))
				// What the channel held when Delete was turned on.
				f.head = tsAt(time.Now().Add(skew - 3*time.Second))
			})
			f.waitArmed()
			f.waitHead()
			f.unarm()
			began := time.Now()
			f.mark()
			r := f.waitRunOf("scheduled", stepIs(stepDelete, statusScheduled))
			s := r.Steps[stepDelete]
			if n := r.Steps[stepNotify]; n == nil || n.Status != statusDone || f.posts("reactions.add", "inbox_tray") != 1 {
				t.Fatal("no saved mark on a thread posted after the rule", r.Steps[stepNotify])
			}
			if time.Unix(s.Due, 0).Before(began.Add(time.Minute)) || f.posts("reactions.add", "hourglass_flowing_sand") != 1 {
				t.Fatal("no undo window of a minute, or no marker", s)
			}
			if base, _ := f.a.hasBaseline("fixture", f.key()); base {
				t.Fatal("a thread posted after the rule is recorded as marked before it")
			}
			// A new save of it and the scan that arms the channel record
			// nothing against it either.
			f.a.deleteArchived("fixture", f.key())
			f.a.deleteScanned(f.workspace(), "CFIXTURE", core.ViewThreads, core.Scan{RepliesRead: true, Approved: []pluginapi.Key{f.key()}})
			if base, _ := f.a.hasBaseline("fixture", f.key()); base {
				t.Fatal("a later save or the arming scan recorded it as marked before the rule")
			}
			f.unarm()
			if e := f.a.deleteAllowedNow(f.workspace(), f.key(), s.Epoch); e != nil {
				t.Fatal("its delete is refused while the channel is unread:", e)
			}
			f.quiet("deleted inside the undo window")
			// Hold the worker: the runs below use a controlled clock.
			f.a.builtin.mu.Lock()
			defer f.a.builtin.mu.Unlock()
			entry, _ := f.a.Manager.Entry("fixture")
			snap, e := readSnapshot(f.a.ctx, entry.Workspace, f.key())
			if e != nil || snap == nil {
				t.Fatal(e)
			}
			if r, e = f.a.loadRun("fixture", f.key()); e != nil || r == nil {
				t.Fatal(e)
			}
			s = r.Steps[stepDelete]
			due := time.Unix(s.Due, 0)
			f.a.deleteStep(f.a.ctx, entry, f.key(), r, snap, true, due.Add(-time.Nanosecond))
			if n := f.fake.Calls("chat.delete"); n != 0 || s.Status != statusScheduled {
				t.Fatalf("deleted before the window ended (%d calls): %+v", n, s)
			}
			if skew > 0 {
				// The fake source deletes nothing it dates in the future.
				return
			}
			f.a.deleteStep(f.a.ctx, entry, f.key(), r, snap, true, due)
			if n := f.fake.Calls("chat.delete"); n == 0 || s.Status != statusDone {
				t.Fatalf("not deleted when the window ended, channel still unread (%d calls): %+v", n, s)
			}
		})
	}
}

// The baseline cannot be bypassed by clocks. A thread that existed and was
// marked before the rule is found while its channel is unread; its date is
// minutes or hours ahead of or behind this computer's clock. It is never
// deleted and never scheduled: it is kept, or a person is asked.
func TestThreadMarkedBeforeRuleNeverDeletedUnderSkew(t *testing.T) {
	for name, skew := range map[string]time.Duration{"platform 2 hours behind": -2 * time.Hour, "platform 7 minutes behind": -7 * time.Minute, "platform 7 minutes ahead": 7 * time.Minute, "platform 2 hours ahead": 2 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			f := newBuiltinFixtureWith(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
				f.cleanup = freshCleanup
				f.history = true
				// Posted and marked before the app (and so the rule) started.
				f.root = tsAt(time.Now().Add(skew))
				f.reactions["white_check_mark"] = []string{"UOWNER"}
				f.reactions["wastebasket"] = []string{"UOWNER"}
			})
			f.waitHead()
			f.waitRunOf("decided", func(r *runState) bool {
				return stepIs(stepDelete, statusSkipped)(r) || stepIs(stepDelete, statusConfirm)(r)
			})
			if f.a.newThread("fixture", f.key()) {
				t.Fatal("a thread that existed when the rule began counts as posted after it")
			}
			f.waitArmed()
			// Found again while unread, and marked again by live events.
			f.unarm()
			f.mark()
			if _, e := f.a.Manager.ArchiveNow(f.a.ctx, "fixture", f.key()); e != nil {
				t.Fatal(e)
			}
			f.arm()
			f.react("wastebasket", "UOWNER", true)
			f.quiet("a thread marked before delete was turned on was deleted")
			r, _ := f.a.loadRun("fixture", f.key())
			if s := r.Steps[stepDelete]; s.Status != statusSkipped && s.Status != statusConfirm || s.Due != 0 {
				t.Fatal("scheduled for deletion:", s)
			}
			if f.posts("reactions.add", "hourglass_flowing_sand") != 0 {
				t.Fatal("it was given the deleting-soon marker")
			}
		})
	}
}

// The review's first case: polling only, an old message, and its reaction
// appears while its channel is still being read under the rule (no live
// event says when). The message's age says nothing about the reaction's:
// it is neither deleted nor kept as "reacted before delete was turned on",
// a person is asked.
func TestOldThreadReactedAfterEnableWaitsForPerson(t *testing.T) {
	f := newBuiltinFixture(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`)
	f.waitArmed()
	f.waitHead()
	f.unarm()
	f.setReactions("white_check_mark", "wastebasket")
	if _, e := f.a.Manager.ArchiveNow(f.a.ctx, "fixture", builtinKey); e != nil {
		t.Fatal(e)
	}
	r := f.waitRun("asked", stepIs(stepDelete, statusConfirm))
	if s := r.Steps[stepDelete]; s.Error != askReason || s.Due != 0 {
		t.Fatal(s)
	}
	f.quiet("deleted without the person")
	if r, _ = f.a.loadRun("fixture", builtinKey); r.Steps[stepDelete].Status != statusConfirm {
		t.Fatal("no longer waiting for the person:", r.Steps[stepDelete])
	}
}

// The review's second case: a thread posted after the rule began, but
// before the channel's newest message was read, on a platform whose clock
// trails this computer's. It is not new by the channel's order, and its
// date is before the rule began by this clock; that proves nothing about
// its reaction, so a person is asked.
func TestThreadBehindClockBeforeHeadReadWaitsForPerson(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.cleanup = freshCleanup
		f.root = tsAt(time.Now().Add(-7 * time.Minute))
	})
	f.waitArmed()
	f.waitHead()
	if f.a.newThread("fixture", f.key()) {
		t.Fatal("a thread that is the channel's newest message counts as posted after it")
	}
	f.unarm()
	f.setReactions("white_check_mark", "wastebasket")
	if _, e := f.a.Manager.ArchiveNow(f.a.ctx, "fixture", f.key()); e != nil {
		t.Fatal(e)
	}
	r := f.waitRunOf("asked", stepIs(stepDelete, statusConfirm))
	if s := r.Steps[stepDelete]; s.Error != askReason || s.Due != 0 {
		t.Fatal(s)
	}
	f.quiet("deleted without the person")
}

// Only proof keeps without asking: the workflow saw the thread approved,
// under the same approval rule, before the rule began. Seen under another
// approval rule, or not before the rule began, proves nothing.
func TestThreadSeenApprovedBeforeRuleKept(t *testing.T) {
	for name, c := range map[string]struct {
		ago  int64
		rule string
		kept bool
	}{
		"seen before the rule":        {ago: 60, kept: true},
		"seen under another approval": {ago: 60, rule: "another"},
		"seen as the rule began":      {ago: 0},
		"seen after the rule began":   {ago: -5},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuiltinFixture(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`)
			f.waitArmed()
			f.waitHead()
			f.unarm()
			var since int64
			if e := f.a.db.QueryRow("SELECT since FROM delete_epochs WHERE workspace='fixture'").Scan(&since); e != nil {
				t.Fatal(e)
			}
			rule := c.rule
			if rule == "" {
				rule = approvalSig(f.workspace())
			}
			seen := &runState{Steps: map[string]*stepState{}, Approved: &approvalSeen{At: since - c.ago, Rule: rule}}
			if e := f.a.saveRun("fixture", builtinKey, seen, time.Now()); e != nil {
				t.Fatal(e)
			}
			f.setReactions("white_check_mark", "wastebasket")
			if _, e := f.a.Manager.ArchiveNow(f.a.ctx, "fixture", builtinKey); e != nil {
				t.Fatal(e)
			}
			r := f.waitRun("decided", func(r *runState) bool {
				return stepIs(stepDelete, statusSkipped)(r) || stepIs(stepDelete, statusConfirm)(r)
			})
			d, n := r.Steps[stepDelete], r.Steps[stepNotify]
			if c.kept {
				if d.Status != statusSkipped || d.Error != keptBefore || n == nil || n.Status != statusSkipped {
					t.Fatal("seen approved before the rule, not kept:", d, n)
				}
			} else if d.Status != statusConfirm || d.Error != askReason {
				t.Fatal("nothing proves the reaction is old, yet no person is asked:", d)
			}
			f.quiet("deleted")
		})
	}
}

// Not provable either way: an old thread that a live event shows being
// marked while its channel is unread (another, older approval may be on
// it). It is not deleted and not kept without a word: Activity asks, and
// the person's Keep or Delete now decides. The brake's choices and the
// channel arming leave it alone.
func TestUnprovenThreadWaitsForPerson(t *testing.T) {
	for _, action := range []string{runKeep, runDeleteNow} {
		t.Run(action, func(t *testing.T) {
			f := newBuiltinFixtureWith(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
				f.cleanup = freshCleanup
			})
			send := f.session()
			f.waitArmed()
			f.waitHead()
			f.unarm()
			f.mark()
			r := f.waitRun("asked", stepIs(stepDelete, statusConfirm))
			if s := r.Steps[stepDelete]; s.Error != askReason || s.Due != 0 || s.Epoch == "" {
				t.Fatal(s)
			}
			if n := r.Steps[stepNotify]; n == nil || n.Status != statusDone {
				t.Fatal("a saved thread that waits for a person has no saved mark", n)
			}
			// Nothing but the person moves it.
			f.arm()
			f.react("wastebasket", "UOWNER", false)
			f.react("wastebasket", "UOWNER", true)
			for _, decision := range []string{brakeDelete, brakeKeep} {
				if n, e := f.a.decideBrake(f.a.ctx, "fixture", decision); e != nil || n != 0 {
					t.Fatal("the brake's choice touched it:", decision, n, e)
				}
			}
			if n, e := f.a.queuedDeletes("fixture", pluginapi.Key{}); e != nil || n != 0 {
				t.Fatal("it counts toward the brake:", n, e)
			}
			f.quiet("deleted without the person")
			if r, _ = f.a.loadRun("fixture", builtinKey); r.Steps[stepDelete].Status != statusConfirm {
				t.Fatal("no longer waiting for the person:", r.Steps[stepDelete])
			}
			raw := send("GET", "/activity", nil).Body.String()
			feed := feedOf(raw)
			if !strings.Contains(feed, "Needs you") || !strings.Contains(feed, "cannot tell whether this thread was marked before or after Delete was turned on") || !strings.Contains(raw, keepButton) || !strings.Contains(raw, deleteNowButton) {
				t.Fatalf("Activity does not ask: %s", feed)
			}
			if strings.Contains(feed, "reacted before delete was turned on") {
				t.Fatalf("Activity claims it was marked before: %s", feed)
			}
			for _, path := range []string{"/", "/workflow?workspace=fixture"} {
				if page := send("GET", path, nil).Body.String(); !strings.Contains(shown(page), "Waiting for you: keep or delete?") || runForm(page, runDeleteNow) == "" || runForm(page, runKeep) == "" {
					t.Fatalf("%s: Recent row does not ask", path)
				}
			}
			f.unarm()
			res := send("POST", "/workflow/run", url.Values{"csrf": {csrfOf(t, raw)}, "workspace": {"fixture"}, "channel": {"CFIXTURE"}, "root": {builtinRoot}, "action": {action}})
			if res.Code != http.StatusSeeOther {
				t.Fatal(action, res.Code, res.Body.String())
			}
			want := "Kept in Slack: you chose to keep it"
			if action == runDeleteNow {
				f.waitRun("deleted", stepIs(stepDelete, statusDone))
				want = "Deleted ✓"
			} else {
				f.waitRun("kept", stepIs(stepDelete, statusSkipped))
				f.quiet("deleted after Keep")
			}
			page := send("GET", "/activity", nil).Body.String()
			if !strings.Contains(shown(page), want) || runForm(page, runKeep) != "" || runForm(page, runDeleteNow) != "" || strings.Contains(feedOf(page), "Needs you") {
				t.Fatalf("after %s: %s", action, feedOf(page))
			}
		})
	}
}

// A thread posted since the rule began, but before the channel's newest
// message could be read (here the read fails until later): no live event,
// no proof. It is not kept as "reacted before delete was turned on": a
// person is asked. Delete now still needs the owner's approval reaction.
func TestThreadPostedBeforeHeadReadWaitsForPerson(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.cleanup = freshCleanup
		f.root = tsAt(time.Now().Add(time.Hour))
	})
	f.waitArmed()
	f.waitHead()
	if f.a.newThread("fixture", f.key()) {
		t.Fatal("a thread that is the channel's newest message counts as posted after it")
	}
	f.unarm()
	f.setReactions("white_check_mark", "wastebasket")
	if _, e := f.a.Manager.ArchiveNow(f.a.ctx, "fixture", f.key()); e != nil {
		t.Fatal(e)
	}
	f.waitRunOf("asked", stepIs(stepDelete, statusConfirm))
	f.quiet("deleted without the person")
	// The person says Delete now, but the approval is gone by then.
	f.setReactions("white_check_mark")
	if e := f.a.pendingDeleteAction(f.a.ctx, "fixture", f.key(), runDeleteNow); e != nil {
		t.Fatal(e)
	}
	r := f.waitRunOf("waiting for approval", stepIs(stepDelete, statusWaiting))
	if r.Steps[stepDelete].Confirmed {
		t.Fatal("a called-off delete kept the person's answer", r.Steps[stepDelete])
	}
	f.quiet("deleted without the owner's approval")
}

// No reading of the channel's newest message (the platform refuses): no
// thread is new, whatever its date.
func TestNoHeadNothingIsNew(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.cleanup = freshCleanup
		f.root = tsAt(time.Now().Add(-time.Second))
		f.head = "not-a-message"
	})
	f.waitArmed()
	f.unarm()
	f.mark()
	f.waitRunOf("asked", stepIs(stepDelete, statusConfirm))
	var n int
	if _ = f.a.db.QueryRow("SELECT count(*) FROM delete_heads").Scan(&n); n != 0 || f.a.newThread("fixture", f.key()) {
		t.Fatal("an unreadable answer was taken as the channel's newest message")
	}
	f.quiet("deleted without a reading")
}

// The order is exact and belongs to one epoch and one channel: only a later
// message is new, and a new epoch (here a changed approval reaction)
// forgets the reading, so a thread posted between the two rules is not new
// under the second.
func TestNewThreadOrderAndEpoch(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) { f.head = builtinRoot })
	f.waitArmed()
	if at := f.waitHead(); at != 1000000000*1000000+1 {
		t.Fatal("stored newest message:", at)
	}
	for ts, want := range map[string]bool{"999999999.999999": false, builtinRoot: false, "1000000000.000002": true, tsAt(time.Now()): true, "not-a-time": false} {
		if got := f.a.newThread("fixture", pluginapi.Key{Channel: "CFIXTURE", RootTS: ts}); got != want {
			t.Errorf("%s: new=%v, want %v", ts, got, want)
		}
	}
	later := pluginapi.Key{Channel: "COTHER", RootTS: tsAt(time.Now())}
	if f.a.newThread("fixture", later) {
		t.Error("a thread of a channel that was never read counts as new")
	}
	changed := f.workspace()
	approval := *changed.Cleanup.Approval
	approval.Reactions = []string{"x"}
	changed.Cleanup.Approval = &approval
	if _, _, e := f.a.syncEpoch(changed); e != nil {
		t.Fatal(e)
	}
	if f.a.newThread("fixture", pluginapi.Key{Channel: "CFIXTURE", RootTS: tsAt(time.Now())}) {
		t.Fatal("a new epoch kept the reading of the one before")
	}
}

// The arming scan still records an old thread it saw approved, next to a
// new one it leaves out.
func TestArmingScanBaselinesOnlyOldThreads(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	f.waitArmed()
	f.waitHead()
	f.unarm()
	fresh := pluginapi.Key{Channel: "CFIXTURE", RootTS: tsAt(time.Now())}
	f.a.deleteScanned(f.workspace(), "CFIXTURE", core.ViewThreads, core.Scan{RepliesRead: true, Approved: []pluginapi.Key{builtinKey, fresh}})
	f.waitArmed()
	if !f.baselined() {
		t.Fatal("an old approved thread was not recorded before its channel armed")
	}
	if base, _ := f.a.hasBaseline("fixture", fresh); base {
		t.Fatal("a thread posted after the rule was recorded as marked before it")
	}
}
