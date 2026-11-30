//go:build !noslack && !windows

package web

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Issue #95, the carry authorization (docs/design/v2-non-technical.md): a
// delete carried across a rule change stays bound to the reactions that
// approved it under the rule it was scheduled under. A reaction only a
// newer rule allows never deletes it, however many times the rule changes.

func (f *builtinFixture) carried() *carryRecord {
	f.t.Helper()
	r, e := carryRecordOf(f.a.db, "fixture", builtinKey)
	if e != nil {
		f.t.Fatal(e)
	}
	return r
}

// change applies one configuration change and starts the new delete epoch
// the way the capture goroutine does, without the workflow worker.
func (f *builtinFixture) change(from, to string) {
	f.t.Helper()
	f.editConfig(from, to)
	if _, _, e := f.a.syncEpoch(f.workspace()); e != nil {
		f.t.Fatal(e)
	}
}

func (f *builtinFixture) process() {
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
}

func (f *builtinFixture) deleteState() stepState {
	f.t.Helper()
	r, e := f.a.loadRun("fixture", builtinKey)
	if e != nil || r == nil || r.Steps[stepDelete] == nil {
		f.t.Fatal("no delete step", e)
	}
	return *r.Steps[stepDelete]
}

// makeDue ends the undo window of the fixture thread's delete.
func (f *builtinFixture) makeDue() {
	f.t.Helper()
	f.a.builtin.mu.Lock()
	defer f.a.builtin.mu.Unlock()
	r, _ := f.a.loadRun("fixture", builtinKey)
	r.Steps[stepDelete].Due = time.Now().Add(-time.Second).Unix()
	if e := f.a.saveRun("fixture", builtinKey, r, time.Now()); e != nil {
		f.t.Fatal(e)
	}
}

// dropReaction takes user's reaction off the root without a live event, as
// when it is removed right before the deadline.
func (f *builtinFixture) dropReaction(name, user string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions[name] = slices.DeleteFunc(slices.Clone(f.reactions[name]), func(u string) bool { return u == user })
}

// scheduleCarry schedules the fixture thread's delete from an armed
// channel. others are reactions with the delete emoji from people the rule
// does not let delete yet, on the thread before the owner's.
func scheduleCarry(t *testing.T, cleanup string, approvers []string, others ...string) (*builtinFixture, stepState) {
	t.Helper()
	f := newBuiltinFixtureWith(t, ruleChangeWorkflow, func(f *builtinFixture) { f.cleanup = cleanup })
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	for _, u := range others {
		f.react("wastebasket", u, true)
	}
	for _, u := range approvers {
		f.react("wastebasket", u, true)
	}
	r := f.waitRun("scheduled", func(r *runState) bool {
		s := r.Steps[stepDelete]
		return s != nil && s.Status == statusScheduled && s.Marked
	})
	return f, *r.Steps[stepDelete]
}

func (f *builtinFixture) neverDeleted() {
	f.t.Helper()
	time.Sleep(200 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		f.t.Fatal("deleted a thread its original approval no longer covers")
	}
}

const (
	addBotFrom = "owners: [UOWNER],"
	addBotTo   = "owners: [UOWNER, UDEPLOY],"
)

// R34, R36: the approval is withdrawn after a bot was allowed whose older
// reaction is on the thread. The current rule alone would delete on the
// bot's reaction; the carry authorization keeps the thread.
func TestCarryApprovalWithdrawnNewActorNeverAuthorizes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		event, armed bool
	}{
		{"removed before the deadline", true, false},
		{"removed at the deadline", false, false},
		{"removed at the deadline, channel armed again", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, before := scheduleCarry(t, "", []string{"UOWNER"}, "UDEPLOY")
			f.change(addBotFrom, addBotTo)
			f.process()
			rec := f.carried()
			if s := f.deleteState(); s.Status != statusScheduled || s.Due != before.Due || rec == nil {
				t.Fatalf("not carried on the owner's approval: %+v %+v", s, rec)
			}
			if want := []authorizer{{"wastebasket", "UOWNER", builtinRoot}}; !slices.Equal(rec.authorizers, want) {
				t.Fatalf("authorizers %+v, want only the owner's reaction", rec.authorizers)
			}
			if tc.armed {
				f.arm()
			}
			if tc.event {
				f.react("wastebasket", "UOWNER", false)
			} else {
				f.dropReaction("wastebasket", "UOWNER")
				f.makeDue()
				f.process()
			}
			r := f.waitRun("kept", stepIs(stepDelete, statusSkipped))
			if s := r.Steps[stepDelete]; s.Error != keptCarryOther || s.Marked {
				t.Fatalf("want kept with %q, got %+v", keptCarryOther, s)
			}
			if f.carried() != nil {
				t.Fatal("carry record left on a kept thread")
			}
			f.neverDeleted()
		})
	}
}

// R37: the same change with the approval left in place deletes once, at the
// original time.
func TestCarryApprovalStaysDeletesOnce(t *testing.T) {
	f, before := scheduleCarry(t, "", []string{"UOWNER"}, "UDEPLOY")
	f.change(addBotFrom, addBotTo)
	f.process()
	if s := f.deleteState(); s.Status != statusScheduled || s.Due != before.Due {
		t.Fatalf("not carried: %+v", s)
	}
	f.makeDue()
	f.process()
	f.waitRun("deleted", stepIs(stepDelete, statusDone))
	if f.fake.Calls("chat.delete") != 1 {
		t.Fatal("not deleted exactly once")
	}
}

// R27, R28: two and three changes that all keep the thread. One record
// throughout; its origin never changes, the deadline never moves, and the
// thread is deleted once. Run with nothing in between, with the worker in
// between, and with a scan arming the channel in between.
func TestCarrySuccessiveChangesChain(t *testing.T) {
	edits := [][2]string{
		{"channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]"},
		{"reactions: [wastebasket]}", "reactions: [wastebasket, inbox_tray]}"},
		{addBotFrom, addBotTo},
	}
	for _, n := range []int{2, 3} {
		for _, between := range []string{"nothing", "worker", "scan"} {
			t.Run(map[int]string{2: "two", 3: "three"}[n]+" edits, "+between+" in between", func(t *testing.T) {
				f, before := scheduleCarry(t, "", []string{"UOWNER"}, "UDEPLOY")
				var origin string
				for i, e := range edits[:n] {
					f.change(e[0], e[1])
					switch between {
					case "worker":
						f.process()
					case "scan":
						f.arm()
					}
					id, _, _, _ := f.epochNow()
					rec, s := f.carried(), f.deleteState()
					if rec == nil || rec.epoch != id || rec.hops != i+1 || rec.originEpoch != before.Epoch {
						t.Fatalf("edit %d: carry record %+v (epoch %s, origin %s)", i+1, rec, id, before.Epoch)
					}
					if i == 0 {
						origin = rec.originRule
					}
					if rec.originRule != origin {
						t.Fatalf("edit %d rewrote the origin rule:\n%s\n%s", i+1, origin, rec.originRule)
					}
					if want := []authorizer{{"wastebasket", "UOWNER", builtinRoot}}; !slices.Equal(rec.authorizers, want) {
						t.Fatalf("edit %d: authorizers %+v", i+1, rec.authorizers)
					}
					if s.Status != statusScheduled || s.Due != before.Due || !s.Marked || s.Epoch != id {
						t.Fatalf("edit %d changed the delete: before %+v after %+v", i+1, before, s)
					}
				}
				if f.posts("reactions.remove", "hourglass_flowing_sand") != 0 {
					t.Fatal("marker removed from a carried delete")
				}
				f.makeDue()
				f.process()
				f.waitRun("deleted", stepIs(stepDelete, statusDone))
				if f.fake.Calls("chat.delete") != 1 || f.carried() != nil {
					t.Fatal("not deleted exactly once, or record left")
				}
			})
		}
	}
}

// R29: the bot is allowed first, then the approver is removed. The bot's
// older reaction was never an authorizer, so the second change keeps the
// thread.
func TestCarrySecondChangeCannotPromoteNewActor(t *testing.T) {
	f, _ := scheduleCarry(t, "", []string{"UOWNER"}, "UDEPLOY")
	f.change(addBotFrom, addBotTo)
	if f.carried() == nil {
		t.Fatal("not carried on the owner's approval")
	}
	f.change("owners: [UOWNER, UDEPLOY],", "owners: [UDEPLOY],")
	f.process()
	if s := f.deleteState(); s.Status != statusSkipped || s.Error != keptApprovalEarly || s.Marked {
		t.Fatalf("want kept with %q, got %+v", keptApprovalEarly, s)
	}
	if f.carried() != nil {
		t.Fatal("carry record left on a kept thread")
	}
	f.neverDeleted()
}

// R30: narrowed, then widened again. The reaction dropped at the first
// change does not return to the authorizers, so once the remaining approver
// withdraws, the thread is kept although the current rule would delete it.
func TestCarryAuthorizersOnlyShrink(t *testing.T) {
	two := "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, approval: {who: owner, owners: [UOWNER, UBEN], reactions: [wastebasket]}}"
	f, before := scheduleCarry(t, two, []string{"UOWNER", "UBEN"})
	f.change("owners: [UOWNER, UBEN],", "owners: [UBEN],")
	f.change("owners: [UBEN],", "owners: [UBEN, UOWNER],")
	f.process()
	rec := f.carried()
	if rec == nil || rec.hops != 2 || !slices.Equal(rec.authorizers, []authorizer{{"wastebasket", "UBEN", builtinRoot}}) {
		t.Fatalf("want carried twice on UBEN alone, got %+v", rec)
	}
	if s := f.deleteState(); s.Status != statusScheduled || s.Due != before.Due {
		t.Fatalf("not carried: %+v", s)
	}
	f.dropReaction("wastebasket", "UBEN")
	f.makeDue()
	f.process()
	if s := f.deleteState(); s.Status != statusSkipped || s.Error != keptCarryOther {
		t.Fatalf("want kept with %q, got %+v", keptCarryOther, s)
	}
	if !f.baselined() {
		t.Fatal("the remaining older reaction is not baselined")
	}
	f.neverDeleted()
}

// R38: carried on two approvers; one withdraws, the other still authorizes.
func TestCarryOneOfTwoAuthorizersIsEnough(t *testing.T) {
	two := "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, approval: {who: owner, owners: [UOWNER, UBEN], reactions: [wastebasket]}}"
	f, _ := scheduleCarry(t, two, []string{"UOWNER", "UBEN"})
	f.change("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
	f.dropReaction("wastebasket", "UOWNER")
	f.makeDue()
	f.process()
	f.waitRun("deleted", stepIs(stepDelete, statusDone))
	if f.fake.Calls("chat.delete") != 1 {
		t.Fatal("not deleted exactly once")
	}
}

// R32: nothing is carried across Delete being off, and nothing returns when
// it is turned on again.
func TestCarryEndsWhenDeleteTurnedOff(t *testing.T) {
	f, _ := scheduleCarry(t, "", []string{"UOWNER"})
	f.change("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
	if f.carried() == nil {
		t.Fatal("not carried")
	}
	f.change("delete: {enabled: true,", "delete: {enabled: false,")
	f.process()
	if s := f.deleteState(); s.Status != statusSkipped || s.Error != keptOff || f.carried() != nil {
		t.Fatalf("want kept with %q and no record, got %+v %+v", keptOff, s, f.carried())
	}
	f.change("delete: {enabled: false,", "delete: {enabled: true,")
	f.process()
	if s := f.deleteState(); s.Status != statusSkipped {
		t.Fatalf("delete returned after Delete was turned on again: %+v", s)
	}
	f.neverDeleted()
}

// R41, R23: a record that cannot be trusted, or an epoch without a stored
// rule, carries nothing; the thread is never deleted on the current rule
// alone.
func TestCarryDamagedEvidenceKeeps(t *testing.T) {
	for name, damage := range map[string]string{
		"no authorizers":      "UPDATE delete_carried SET authorizers='[]' WHERE workspace='fixture'",
		"unreadable list":     "UPDATE delete_carried SET authorizers='{' WHERE workspace='fixture'",
		"origin rule missing": "UPDATE delete_carried SET origin_rule='' WHERE workspace='fixture'",
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := scheduleCarry(t, "", []string{"UOWNER"})
			f.change("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
			if _, e := f.a.db.Exec(damage); e != nil {
				t.Fatal(e)
			}
			f.arm()
			f.makeDue()
			f.process()
			if s := f.deleteState(); s.Status != statusSkipped || s.Error != keptRule {
				t.Fatalf("want kept with %q, got %+v", keptRule, s)
			}
			f.neverDeleted()
		})
	}
	t.Run("epoch without a stored rule", func(t *testing.T) {
		f, _ := scheduleCarry(t, "", []string{"UOWNER"})
		if _, e := f.a.db.Exec("UPDATE delete_epochs SET rule='' WHERE workspace='fixture'"); e != nil {
			t.Fatal(e)
		}
		f.change("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
		f.process()
		if s := f.deleteState(); s.Status != statusSkipped || s.Error != keptRule || f.carried() != nil {
			t.Fatalf("want kept with %q, got %+v", keptRule, s)
		}
		f.neverDeleted()
	})
}

// R6, R7: replies stop counting. A thread approved on its first message is
// carried; one approved only on a reply is kept.
func TestCarryRepliesNoLongerCount(t *testing.T) {
	inThread := `{delete: {enabled: true, in_thread: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`
	for _, onReply := range []bool{false, true} {
		t.Run(map[bool]string{false: "first message", true: "reply"}[onReply], func(t *testing.T) {
			f := newBuiltinFixtureWith(t, inThread, func(f *builtinFixture) {
				if onReply {
					f.replies = []pluginapi.Message{{"ts": builtinReply, "thread_ts": builtinRoot, "user": "UBOT", "text": "reply", "reactions": ownerReaction("wastebasket")}}
				}
			})
			f.waitArmed()
			f.react("white_check_mark", "UOWNER", true)
			if !onReply {
				f.react("wastebasket", "UOWNER", true)
			}
			before := *f.waitRun("scheduled", stepIs(stepDelete, statusScheduled)).Steps[stepDelete]
			f.change("in_thread: true,", "in_thread: false,")
			f.process()
			s := f.deleteState()
			if onReply && (s.Status != statusSkipped || s.Error != keptReply) {
				t.Fatalf("want kept with %q, got %+v", keptReply, s)
			}
			if !onReply && (s.Status != statusScheduled || s.Due != before.Due || f.carried() == nil) {
				t.Fatalf("not carried: %+v", s)
			}
		})
	}
}

// A new epoch may start on the capture goroutine while the worker holds a
// run state it loaded before. Saving that stale copy must not undo the
// carry: the next reconcile would keep a delete that is still valid.
func TestStaleRunSaveDoesNotUndoCarry(t *testing.T) {
	f, before := scheduleCarry(t, "", []string{"UOWNER"})
	f.a.builtin.mu.Lock()
	stale, e := f.a.loadRun("fixture", builtinKey)
	if e != nil || stale == nil {
		t.Fatal(e)
	}
	// The rule changes and the new epoch starts; the worker still holds
	// the state of the old one.
	f.change("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
	id, _, _, _ := f.epochNow()
	if stale.Steps[stepDelete].Epoch == id {
		t.Fatal("the held state is not stale")
	}
	stale.step(stepSave).At = time.Now().Unix()
	if e := f.a.saveRun("fixture", builtinKey, stale, time.Now()); e != nil {
		t.Fatal(e)
	}
	f.a.builtin.mu.Unlock()
	if s := f.deleteState(); s.Epoch != id || s.Status != statusScheduled || s.Due != before.Due {
		t.Fatalf("stale save overwrote the carried delete: %+v (epoch %s)", s, id)
	}
	f.process()
	if s := f.deleteState(); s.Status != statusScheduled || s.Due != before.Due || f.carried() == nil {
		t.Fatalf("valid pending delete cancelled after a stale save: %+v", s)
	}
	f.makeDue()
	f.process()
	f.waitRun("deleted", stepIs(stepDelete, statusDone))
	if f.fake.Calls("chat.delete") != 1 {
		t.Fatal("not deleted exactly once")
	}
}

// The same interleaving under the race detector: epochs start on one
// goroutine while another loads, changes and saves the run, as the worker
// does. However they interleave, the delete ends in the current epoch with
// its record, its deadline untouched.
func TestEpochStartRacesRunSave(t *testing.T) {
	f, before := scheduleCarry(t, "", []string{"UOWNER"})
	// Keep capture and the worker out of the way: only the two loops run.
	ws := f.workspace()
	const rounds = 40
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range rounds {
			f.a.epochMu.Lock()
			_, e := f.a.startEpochLocked(ws, epochSignature(ws), "")
			f.a.epochMu.Unlock()
			if e != nil {
				t.Error(e)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range rounds * 4 {
			f.a.builtin.mu.Lock()
			r, e := f.a.loadRun("fixture", builtinKey)
			if e == nil && r != nil {
				time.Sleep(time.Duration(i%3) * time.Millisecond)
				r.step(stepSave).At = int64(i)
				e = f.a.saveRun("fixture", builtinKey, r, time.Now())
			}
			f.a.builtin.mu.Unlock()
			if e != nil {
				t.Error(e)
				return
			}
		}
	}()
	wg.Wait()
	id, _, _, _ := f.epochNow()
	s, rec := f.deleteState(), f.carried()
	if s.Status != statusScheduled || s.Epoch != id || s.Due != before.Due {
		t.Fatalf("pending delete lost in the race: %+v (epoch %s)", s, id)
	}
	if rec == nil || rec.epoch != id || rec.originEpoch != before.Epoch {
		t.Fatalf("carry record lost in the race: %+v (epoch %s)", rec, id)
	}
}

func TestMergeDelete(t *testing.T) {
	loaded := &stepState{Status: statusScheduled, Due: 100, Epoch: "a", Marked: true}
	carried := &stepState{Status: statusScheduled, Due: 100, Epoch: "b", Marked: true}
	kept := &stepState{Status: statusSkipped, Error: keptChannel, Marked: true}
	for _, tc := range []struct {
		name            string
		mine, cur, want stepState
	}{
		{"nothing changed underneath", stepState{Status: statusHeld, Epoch: "a"}, *loaded, stepState{Status: statusHeld, Epoch: "a"}},
		{"carried underneath keeps the new epoch", stepState{Status: statusScheduled, Due: 100, Epoch: "a"}, *carried, stepState{Status: statusScheduled, Due: 100, Epoch: "b"}},
		{"kept underneath stays kept", stepState{Status: statusScheduled, Due: 100, Epoch: "a"}, *kept, stepState{Status: statusSkipped, Error: keptChannel}},
		{"a finished delete wins", stepState{Status: statusDone, Deleted: 3}, *kept, stepState{Status: statusDone, Deleted: 3}},
		{"rescheduled under a newer epoch stays", stepState{Status: statusScheduled, Due: 200, Epoch: "c"}, *carried, stepState{Status: statusScheduled, Due: 200, Epoch: "c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := *mergeDelete(&tc.mine, loaded, &tc.cur); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
