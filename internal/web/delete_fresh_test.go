//go:build !noslack && !windows

package web

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A thread marked while its channel is still being read under a new delete
// rule (the minutes after Delete is turned on or the rule is edited): one
// posted after the rule began is deleted like any other, every other one is
// kept exactly as before, with a reason that is true.

// tsAt is a first-message id posted at t on the fake source's clock.
func tsAt(t time.Time) string { return fmt.Sprintf("%d.000001", t.Unix()) }

func (f *builtinFixture) key() pluginapi.Key {
	return pluginapi.Key{Channel: "CFIXTURE", RootTS: f.root}
}

// clockReading is the platform time stored with the fixture's epoch.
func (f *builtinFixture) clockReading() int64 {
	f.t.Helper()
	var at int64
	if e := f.a.db.QueryRow("SELECT platform_since FROM delete_epochs WHERE workspace='fixture'").Scan(&at); e != nil {
		f.t.Fatal(e)
	}
	return at
}

func (f *builtinFixture) waitClock() int64 {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if at := f.clockReading(); at > 0 {
			return at
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatal("the platform's clock was never read for the epoch")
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
	f.t.Fatalf("timed out waiting for %s; delete: %+v", what, r)
	return nil
}

// mark is what a person does to have a thread saved and deleted: the
// trigger and the owner's approval, each reported by a live event.
func (f *builtinFixture) mark() {
	f.react("wastebasket", "UOWNER", true)
	f.react("white_check_mark", "UOWNER", true)
}

// The bug: Delete is on, the channel has not been read completely yet, and
// a thread posted after that is marked. It is saved, gets its saved mark and
// its delete is scheduled with the undo window; the delete is allowed while
// the channel is still unarmed.
func TestThreadPostedAfterRuleDeletesWhileChannelUnread(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`, func(f *builtinFixture) {
		f.root = tsAt(time.Now().Add(time.Hour))
	})
	f.waitArmed()
	f.waitClock()
	f.unarm()
	f.mark()
	r := f.waitRunOf("scheduled", stepIs(stepDelete, statusScheduled))
	if n := r.Steps[stepNotify]; n == nil || n.Status != statusDone || f.posts("reactions.add", "inbox_tray") != 1 {
		t.Fatal("no saved mark on a thread posted after the rule", r.Steps[stepNotify])
	}
	if d := r.Steps[stepDelete]; d.Due < time.Now().Add(59*time.Minute).Unix() || f.posts("reactions.add", "hourglass_flowing_sand") != 1 {
		t.Fatal("no undo window or marker", d)
	}
	if base, _ := f.a.hasBaseline("fixture", f.key()); base {
		t.Fatal("a thread posted after the rule is recorded as marked before it")
	}
	if e := f.a.deleteAllowedNow(f.workspace(), f.key(), r.Steps[stepDelete].Epoch); e != nil {
		t.Fatal("its delete is refused while the channel is unread:", e)
	}
	// A new save of it (a reply, the due refresh) and the scan that arms the
	// channel record nothing against it either.
	f.a.deleteArchived("fixture", f.key())
	f.a.deleteScanned(f.workspace(), "CFIXTURE", core.ViewThreads, core.Scan{RepliesRead: true, Approved: []pluginapi.Key{f.key()}})
	if base, _ := f.a.hasBaseline("fixture", f.key()); base {
		t.Fatal("a later save or the arming scan recorded it as marked before the rule")
	}
	if e := f.a.deleteAllowedNow(f.workspace(), f.key(), r.Steps[stepDelete].Epoch); e != nil {
		t.Fatal(e)
	}
}

// The same thread with no undo window is deleted while the channel is
// still unread. The fake source deletes nothing dated in the future, so the
// thread is posted a few seconds after the app starts and marked once that
// moment has passed, as in the report.
func TestThreadPostedAfterRuleDeleted(t *testing.T) {
	posted := time.Now().Add(12 * time.Second)
	f := newBuiltinFixtureWith(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.root = tsAt(posted)
		// As the browser setup writes it: no minimum age.
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}"
	})
	f.waitArmed()
	f.waitClock()
	if !f.a.postedAfterRule("fixture", f.key()) {
		t.Fatal("the app took too long to start for this test's timing")
	}
	f.unarm()
	time.Sleep(time.Until(posted.Add(2 * time.Second)))
	f.mark()
	f.waitRunOf("deleted", stepIs(stepDelete, statusDone))
	var armed int
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture'").Scan(&armed)
	if armed != 0 || f.fake.Calls("chat.delete") == 0 || f.posts("reactions.add", "inbox_tray") != 1 {
		t.Fatal("not deleted while the channel was unread", armed)
	}
}

// Unchanged: a thread posted and marked before the rule, found while the
// channel is unread, is saved and kept with "reacted before delete was
// turned on", although the platform's clock is known.
func TestThreadMarkedBeforeRuleStillKept(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.history = true
		f.reactions["white_check_mark"] = []string{"UOWNER"}
		f.reactions["wastebasket"] = []string{"UOWNER"}
	})
	r := f.waitRun("kept", stepIs(stepDelete, statusSkipped))
	if reason := r.Steps[stepDelete].Error; reason != keptBefore && reason != skippedBefore {
		t.Fatal("reason", reason)
	}
	if n := r.Steps[stepNotify]; n == nil || n.Status != statusSkipped {
		t.Fatal("notify", n)
	}
	f.waitClock()
	f.waitArmed()
	if f.a.postedAfterRule("fixture", builtinKey) {
		t.Fatal("an old thread counts as posted after the rule")
	}
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 || f.posts("reactions.add", "inbox_tray") != 0 {
		t.Fatal("a thread marked before delete was turned on was deleted or notified")
	}
}

// The same, found by a new save while the channel is unread (no live event
// said it was just marked): kept, "reacted before delete was turned on".
func TestOldThreadOldReactionKeptBefore(t *testing.T) {
	f := newBuiltinFixture(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`)
	f.waitArmed()
	f.waitClock()
	f.unarm()
	f.setReactions("white_check_mark", "wastebasket")
	if _, e := f.a.Manager.ArchiveNow(f.a.ctx, "fixture", builtinKey); e != nil {
		t.Fatal(e)
	}
	r := f.waitRun("kept", stepIs(stepDelete, statusSkipped))
	if r.Steps[stepDelete].Error != keptBefore || r.Steps[stepNotify].Status != statusSkipped || r.Steps[stepNotify].Error != keptBefore {
		t.Fatal("reason", r.Steps[stepDelete], r.Steps[stepNotify])
	}
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 || f.posts("reactions.add", "inbox_tray") != 0 {
		t.Fatal("deleted or notified")
	}
}

// An old thread that a live event shows being marked while the channel is
// unread: nothing proves the approval is new (another, older one may be on
// it), so it is kept as before, but the reason no longer claims it was
// marked before delete was turned on.
func TestOldThreadMarkedWhileUnreadKeptWithTrueReason(t *testing.T) {
	f := newBuiltinFixture(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`)
	f.waitArmed()
	f.waitClock()
	f.unarm()
	f.mark()
	r := f.waitRun("kept", stepIs(stepDelete, statusSkipped))
	if r.Steps[stepDelete].Error != keptChecking || r.Steps[stepNotify].Status != statusSkipped {
		t.Fatal("reason", r.Steps[stepDelete], r.Steps[stepNotify])
	}
	if chip := deleteChip("Fixture", r.Steps[stepDelete], time.Now()); chip.Text != "Kept in Fixture: it was marked while ChatKeeper was still checking this channel after the rule changed" {
		t.Fatal(chip.Text)
	}
	// Still kept once the channel is read, and when marked again.
	f.arm()
	f.react("wastebasket", "UOWNER", false)
	f.react("wastebasket", "UOWNER", true)
	time.Sleep(500 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 || f.posts("reactions.add", "inbox_tray") != 0 {
		t.Fatal("an old thread marked while its channel was unread was deleted or notified")
	}
}

// No trusted reading of the platform's clock (here: the answer came from a
// cache): no thread counts as new, whatever its date. It is kept, and since
// it was posted after the rule by this computer's clock the reason says so.
func TestNoClockReadingKeepsEverything(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.root = tsAt(time.Now().Add(time.Hour))
		f.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Age", "30")
			fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UBOT"}`)
		}
	})
	f.waitArmed()
	f.unarm()
	f.mark()
	r := f.waitRunOf("kept", stepIs(stepDelete, statusSkipped))
	if f.clockReading() != 0 {
		t.Fatal("a cached answer was taken as the platform's time")
	}
	if r.Steps[stepDelete].Error != keptChecking {
		t.Fatal("reason", r.Steps[stepDelete])
	}
	time.Sleep(300 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 || f.posts("reactions.add", "inbox_tray") != 0 {
		t.Fatal("deleted or notified without a clock reading")
	}
}

// The two clocks are only ever combined in the safe direction: the stored
// time is the later of the platform's and this computer's. A platform
// answer dated long ago (a wrong or replayed date) makes nothing new.
func TestClockReadingNeverEarlierThanLocal(t *testing.T) {
	started := time.Now()
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		// Posted an hour before the rule; the platform claims it is 2001.
		f.root = tsAt(started.Add(-time.Hour))
		f.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Date", time.Unix(1000000000, 0).UTC().Format(http.TimeFormat))
			fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UBOT"}`)
		}
	})
	if at := f.waitClock(); at < started.Unix() {
		t.Fatal("the stored time is earlier than this computer's clock", at)
	}
	f.waitArmed()
	f.unarm()
	f.mark()
	r := f.waitRunOf("kept", stepIs(stepDelete, statusSkipped))
	if r.Steps[stepDelete].Error != keptChecking {
		t.Fatal("reason", r.Steps[stepDelete])
	}
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("deleted on a platform date in the past")
	}
}

// A platform clock ahead of this computer's is taken as it is: a thread
// posted before that reading is not new.
func TestClockReadingAheadOfLocal(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.root = tsAt(time.Now().Add(time.Hour))
		f.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Date", time.Now().Add(2*time.Hour).UTC().Format(http.TimeFormat))
			fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UBOT"}`)
		}
	})
	if at := f.waitClock(); at < time.Now().Add(110*time.Minute).Unix() {
		t.Fatal("the platform's later time was not kept", at)
	}
	f.waitArmed()
	f.unarm()
	f.mark()
	f.waitRunOf("kept", stepIs(stepDelete, statusSkipped))
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("deleted a thread posted before the platform's reading")
	}
}

// The margin, and the reading belonging to one epoch only: a new epoch
// (here a changed approval reaction) forgets it, so a thread posted between
// the two rules is not new under the second.
func TestPostedAfterRuleMarginAndEpoch(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	f.waitArmed()
	at := f.waitClock()
	key := func(d time.Duration) pluginapi.Key {
		return pluginapi.Key{Channel: "CFIXTURE", RootTS: tsAt(time.Unix(at, 0).Add(d))}
	}
	for d, want := range map[time.Duration]bool{-time.Hour: false, 0: false, newThreadMargin - time.Second: false, newThreadMargin + time.Second: true, time.Hour: true} {
		if got := f.a.postedAfterRule("fixture", key(d)); got != want {
			t.Errorf("posted %v after the reading: new=%v, want %v", d, got, want)
		}
	}
	if f.a.postedAfterRule("fixture", pluginapi.Key{Channel: "CFIXTURE", RootTS: "not-a-time"}) {
		t.Error("a first message without a time counts as new")
	}
	changed := f.workspace()
	approval := *changed.Cleanup.Approval
	approval.Reactions = []string{"x"}
	changed.Cleanup.Approval = &approval
	if _, _, e := f.a.syncEpoch(changed); e != nil {
		t.Fatal(e)
	}
	if f.clockReading() != 0 || f.a.postedAfterRule("fixture", key(time.Hour)) {
		t.Fatal("a new epoch kept the reading of the one before")
	}
}

// The arming scan still records an old thread it saw approved, next to a
// new one it leaves out.
func TestArmingScanBaselinesOnlyOldThreads(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	f.waitArmed()
	at := f.waitClock()
	f.unarm()
	fresh := pluginapi.Key{Channel: "CFIXTURE", RootTS: tsAt(time.Unix(at, 0).Add(time.Hour))}
	f.a.deleteScanned(f.workspace(), "CFIXTURE", core.ViewThreads, core.Scan{RepliesRead: true, Approved: []pluginapi.Key{builtinKey, fresh}})
	f.waitArmed()
	if !f.baselined() {
		t.Fatal("an old approved thread was not recorded before its channel armed")
	}
	if base, _ := f.a.hasBaseline("fixture", fresh); base {
		t.Fatal("a thread posted after the rule was recorded as marked before it")
	}
}
