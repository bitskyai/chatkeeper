//go:build !noslack && !windows

package web

import (
	"fmt"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Regression tests for the third delete-by-default safety review.

// P1: with distinct trigger and approval reactions, a thread that carried
// only the approval before Delete was turned on is never archived by the
// initial scan, yet its channel arms. Adding the trigger later must not
// delete it on the old approval: every thread carrying a deletion-relevant
// reaction joins the baseline before its channel arms. The same holds for
// an approval on a reply when approvals anywhere in the thread count.
func TestApprovalOnlyBeforeEnableKept(t *testing.T) {
	for _, onReply := range []bool{false, true} {
		t.Run(fmt.Sprintf("reply=%t", onReply), func(t *testing.T) {
			f := newBuiltinFixtureWith(t, fmt.Sprintf(`{delete: {enabled: true, undo_minutes: 0, in_thread: %t}}`, onReply), func(f *builtinFixture) {
				f.history = true
				if onReply {
					f.replies = []pluginapi.Message{{"ts": builtinReply, "thread_ts": builtinRoot, "user": "UBOT", "text": "reply", "reactions": ownerReaction("wastebasket")}}
				} else {
					f.reactions["wastebasket"] = []string{"UOWNER"}
				}
			})
			f.waitArmed()
			if !f.baselined() {
				t.Error("an approval-only thread was not baselined before its channel armed")
			}
			f.react("white_check_mark", "UAUTHOR", true)
			r := f.waitRun("asked", stepIs(stepDelete, statusConfirm))
			if r.Steps[stepDelete].Error != askReason {
				t.Fatal("reason", r.Steps[stepDelete])
			}
			time.Sleep(300 * time.Millisecond)
			if f.fake.Calls("chat.delete") != 0 {
				t.Fatal("an approval made before Delete was turned on deleted the thread")
			}
		})
	}
}

// An approval made after the channel armed still deletes: the baseline
// holds only reactions seen before arming.
func TestApprovalAfterArmingDeletes(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{delete: {enabled: true, undo_minutes: 0}}`, func(f *builtinFixture) {
		f.history = true
	})
	f.waitArmed()
	if f.baselined() {
		t.Fatal("an unmarked thread was baselined")
	}
	f.react("wastebasket", "UOWNER", true)
	f.react("white_check_mark", "UAUTHOR", true)
	f.waitRun("deleted", stepIs(stepDelete, statusDone))
}

// When approvals anywhere in the thread count, a complete scan that did
// not read reply reactions cannot have baselined them: it arms nothing.
// One that did baselines what it reports, then arms.
func TestInThreadArmingNeedsReplies(t *testing.T) {
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0, in_thread: true}}`)
	f.waitArmed()
	resume, e := f.a.Manager.SuspendCapture("fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer resume()
	f.unarm()
	f.a.deleteScanned(f.workspace(), "CFIXTURE", core.ViewThreads, core.Scan{Approved: []pluginapi.Key{builtinKey}})
	if _, _, _, armed := f.epochNow(); armed != 0 || f.baselined() {
		t.Fatal("armed without reading replies", armed)
	}
	f.a.deleteScanned(f.workspace(), "CFIXTURE", core.ViewThreads, core.Scan{Approved: []pluginapi.Key{builtinKey}, RepliesRead: true})
	if _, _, _, armed := f.epochNow(); armed != 1 || !f.baselined() {
		t.Fatal("approved thread not baselined before arming", armed)
	}
}
