//go:build !noslack && !windows

package web

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// Issue #95: a rule change re-checks each pending delete against the new
// rule. One the new rule still deletes keeps its due time and marker and
// runs; any other is kept, saying exactly why.

const ruleChangeWorkflow = `{delete: {enabled: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`

// scheduleThenEdit schedules the fixture thread's delete from an armed
// channel, applies one configuration change and lets the worker look at the
// thread under the new rule. It returns the delete as scheduled and after.
func scheduleThenEdit(t *testing.T, from, to string) (f *builtinFixture, before, after stepState) {
	t.Helper()
	f = newBuiltinFixture(t, ruleChangeWorkflow)
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.react("inbox_tray", "UOWNER", true)
	r := f.waitRun("scheduled", func(r *runState) bool {
		s := r.Steps[stepDelete]
		return s != nil && s.Status == statusScheduled && s.Marked
	})
	before = *r.Steps[stepDelete]
	f.editConfig(from, to)
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	r, _ = f.a.loadRun("fixture", builtinKey)
	after = *r.Steps[stepDelete]
	if id, _, _, _ := f.epochNow(); id == before.Epoch && to != "" {
		t.Fatal("the change did not start a new delete epoch")
	}
	return f, before, after
}

// An edit that leaves the thread covered (another channel added) keeps the
// delete as it was, and it runs at its original time although the channel
// is not armed again yet and the due refresh baselines the thread.
func TestRuleChangeKeepsDeleteTheNewRuleStillMakes(t *testing.T) {
	f, before, after := scheduleThenEdit(t, "channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
	if after.Status != statusScheduled || after.Due != before.Due || !after.Marked || after.Error != "" {
		t.Fatalf("pending delete changed by an unrelated edit:\nbefore %+v\nafter  %+v", before, after)
	}
	id, _, _, armed := f.epochNow()
	if after.Epoch != id {
		t.Fatalf("delete not carried into the new epoch %s: %+v", id, after)
	}
	// Its record names the epoch and rule it was scheduled under and the
	// reaction that approved it; the carry armed nothing.
	rec := f.carried()
	if rec == nil || rec.epoch != id || rec.originEpoch != before.Epoch || rec.hops != 1 || !strings.Contains(rec.originRule, `"Channels":["CFIXTURE"]`) {
		t.Fatalf("carry record: %+v", rec)
	}
	if want := []authorizer{{"wastebasket", "UOWNER", builtinRoot}}; !slices.Equal(rec.authorizers, want) {
		t.Fatalf("authorizers %+v, want %+v", rec.authorizers, want)
	}
	if armed != 0 && f.baselined() {
		t.Fatal("carried thread baselined")
	}
	if f.posts("reactions.remove", "hourglass_flowing_sand") != 0 {
		t.Fatal("marker removed although the delete is still scheduled")
	}
	// Due now, with the channel not yet armed under the new rule.
	f.a.builtin.mu.Lock()
	r, _ := f.a.loadRun("fixture", builtinKey)
	r.Steps[stepDelete].Due = time.Now().Add(-time.Second).Unix()
	if e := f.a.saveRun("fixture", builtinKey, r, time.Now()); e != nil {
		t.Fatal(e)
	}
	f.unarm()
	f.a.builtin.mu.Unlock()
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	f.waitRun("deleted", stepIs(stepDelete, statusDone))
	if f.fake.Calls("chat.delete") != 1 {
		t.Fatal("carried delete did not run exactly once")
	}
	if f.carried() != nil {
		t.Fatal("carry record left after the delete")
	}
}

// A delete reaction added next to the old one still covers the approval.
func TestRuleChangeAddedDeleteReactionKeepsDelete(t *testing.T) {
	_, before, after := scheduleThenEdit(t, "reactions: [wastebasket]}", "reactions: [wastebasket, inbox_tray]}")
	if after.Status != statusScheduled || after.Due != before.Due || !after.Marked {
		t.Fatalf("covered delete reaction cancelled the delete: %+v", after)
	}
}

func TestRuleChangeCancelsWithReason(t *testing.T) {
	cases := []struct{ name, from, to, reason, shown string }{
		{"delete off", "delete: {enabled: true,", "delete: {enabled: false,", keptOff, "delete was turned off"},
		{"channel removed", "channels: [CFIXTURE]", "channels: [COTHER]", keptChannel, "this channel is no longer included"},
		// Changing an emoji is a new rule for that emoji: a reaction with
		// the new one may predate it, so the delete is kept even though
		// the thread happens to carry the new emoji too.
		{"delete reaction changed", "reactions: [wastebasket]}", "reactions: [inbox_tray]}", keptDeleteEmoji, "the delete reaction changed"},
		{"archive reaction changed", "reactions: [white_check_mark], match: any", "reactions: [inbox_tray], match: any", keptArchiveEmoji, "the archive reaction changed"},
		{"approver removed", "owners: [UOWNER],", "owners: [UOTHER],", keptApprovalGone, "approval no longer counts"},
		{"archive now needs every reaction", "reactions: [white_check_mark], match: any", "reactions: [white_check_mark, thumbsup], match: all", keptArchiveRule, "the rule no longer archives it"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, _, after := scheduleThenEdit(t, tc.from, tc.to)
			if after.Status != statusSkipped || after.Error != tc.reason || after.Marked {
				t.Fatalf("want kept with %q, got %+v", tc.reason, after)
			}
			if why := keptWhy(after.Error); !strings.Contains(why, tc.shown) {
				t.Fatalf("shown reason %q, want %q", why, tc.shown)
			}
			if f.posts("reactions.remove", "hourglass_flowing_sand") != 1 {
				t.Fatal("marker left on a kept thread")
			}
			time.Sleep(200 * time.Millisecond)
			if f.fake.Calls("chat.delete") != 0 {
				t.Fatal("deleted after the new rule stopped deleting it")
			}
		})
	}
}

// A delete the older rule would have kept (the thread is in its baseline)
// is not carried: the new rule never makes it deletable.
func TestRuleChangeDoesNotCarryUnarmedDelete(t *testing.T) {
	f := newBuiltinFixture(t, ruleChangeWorkflow)
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	// The thread counts as archived before its channel armed.
	if _, e := f.a.db.Exec("INSERT INTO delete_baseline(workspace,channel,root,at) VALUES('fixture','CFIXTURE',?,1)", builtinRoot); e != nil {
		t.Fatal(e)
	}
	f.editConfig("channels: [CFIXTURE]", "channels: [CFIXTURE, COTHER]")
	f.a.builtinProcess(f.a.ctx, builtinItem{ws: "fixture", k: builtinKey})
	r, _ := f.a.loadRun("fixture", builtinKey)
	// Kept either by the older rule's own gate or because it is not carried.
	if s := r.Steps[stepDelete]; s.Status != statusSkipped || s.Error != keptRule && s.Error != keptBefore || f.carried() != nil {
		t.Fatal("baselined delete carried into the new rule", s)
	}
	time.Sleep(200 * time.Millisecond)
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("deleted a baselined thread")
	}
}
