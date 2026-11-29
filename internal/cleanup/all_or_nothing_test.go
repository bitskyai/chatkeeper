//go:build !windows

package cleanup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// refusing refuses to delete the messages in refuse.
type refusing struct {
	driver
	refuse map[string]bool
	err    error
}

func (d *refusing) Reason(_ context.Context, m pluginapi.Message) (string, error) {
	if d.err != nil {
		return "", d.err
	}
	if d.refuse[m["ts"].(string)] {
		return "message belongs to another author", nil
	}
	return "", nil
}

// All or nothing: before the first delete every message is checked with
// the current credential; one refusal keeps the whole thread, and says so.
func TestAllOrNothingKeepsWholeThread(t *testing.T) {
	w, s := fixture(t)
	w.Cleanup.MinAge = 0
	d := &refusing{refuse: map[string]bool{"1000000001.000001": true, "1000000002.000001": true}}
	r := Run(context.Background(), w, s, d, true)
	th := r.Threads[0]
	if th.Status != "kept" || len(d.calls) != 0 {
		t.Fatalf("%+v %v", th, d.calls)
	}
	if !strings.HasPrefix(th.Reason, "kept: 2 of 3 messages can't be deleted with the current access, so nothing in this thread was deleted: message belongs to another author") {
		t.Fatal(th.Reason)
	}
	// A failed check is an error, not a decision to keep.
	d = &refusing{err: errors.New("rate limited")}
	if th := Run(context.Background(), w, s, d, true).Threads[0]; th.Status == "kept" || len(d.calls) != 0 {
		t.Fatalf("%+v", th)
	}
	// Every message deletable: the whole thread goes.
	d = &refusing{}
	if th := Run(context.Background(), w, s, d, true).Threads[0]; th.Status != "deleted" || len(d.calls) != 3 {
		t.Fatalf("%+v %v", th, d.calls)
	}
}

// Approval on a reply counts only for the built-in Delete step with
// in_thread; the root rule is unchanged everywhere else.
func TestThreadApproved(t *testing.T) {
	w, _ := fixture(t)
	approval := pluginapi.Trigger{Who: "owner", Owners: []string{"UOWNER"}, Reactions: []string{"bin"}}
	w.Cleanup.Approval = &approval
	reply := pluginapi.Message{"ts": "2", "reactions": []any{map[string]any{"name": "bin", "users": []any{"UOWNER"}, "count": 1}}}
	msgs := []pluginapi.Message{{"ts": "1"}, reply}
	if ThreadApproved(w, msgs) {
		t.Fatal("reply approval counted without the Delete step")
	}
	w.Workflow.Delete.Enabled, w.Workflow.Delete.InThread = true, true
	if !ThreadApproved(w, msgs) {
		t.Fatal("reply approval ignored with in_thread")
	}
	w.Workflow.Mode = pluginapi.WorkflowBuilder
	if ThreadApproved(w, msgs) {
		t.Fatal("in_thread applied outside the built-in workflow")
	}
	if ThreadApproved(w, nil) {
		t.Fatal("empty thread approved")
	}
}
