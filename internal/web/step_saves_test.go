//go:build !noslack && !windows

package web

import (
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A thread only a Workflow Builder step saved (ChatKeeper's own workflow
// never started on it) must not read "File ⏳" or "Deleting soon ⏳": no delete
// is scheduled. Home and Activity say what saved it. A thread with a real
// scheduled delete still says "Deleting in …" and not "Workflow Builder".
func TestStepSavedThreadIsNotDeletingSoon(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, delete: {enabled: true, undo_minutes: 60}}`)
	send := f.session()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	for _, path := range []string{"/", "/activity"} {
		page := shown(send("GET", path, nil).Body.String())
		if !strings.Contains(page, "Deleting in") || strings.Contains(page, "Workflow Builder step") {
			t.Fatalf("%s: a built-in thread with a scheduled delete: %s", path, page)
		}
	}

	// Now the same thread as a step saved it: no built-in run, a step record.
	if _, e := f.a.db.Exec("DELETE FROM builtin_workflow_runs"); e != nil {
		t.Fatal(e)
	}
	f.a.noteStepSave("fixture", pluginapi.ActionRequest{Action: pluginapi.ActionSaveFile, Thread: builtinKey}, nil)
	for _, path := range []string{"/", "/activity"} {
		page := shown(send("GET", path, nil).Body.String())
		for _, bad := range []string{"Deleting soon", "Deleting in", "File ⏳", "Kept in Slack"} {
			if strings.Contains(page, bad) {
				t.Errorf("%s says %q for a thread only a step saved: %s", path, bad, page)
			}
		}
		if !strings.Contains(page, "Saved by a Workflow Builder step (Save thread file)") {
			t.Errorf("%s does not say a step saved it: %s", path, page)
		}
	}
}

func TestSettleStepSavedKeepsRealState(t *testing.T) {
	steps := map[string]*stepState{
		stepSave:   {Status: statusPending},
		stepDelete: {Status: statusSkipped, Error: keptBefore},
	}
	settleStepSaved(steps)
	if len(steps) != 0 {
		t.Fatalf("empty states stayed: %v", steps)
	}
	steps = map[string]*stepState{stepSave: {Status: statusDone}, stepDelete: {Status: statusScheduled, Due: 1}}
	settleStepSaved(steps)
	if len(steps) != 2 {
		t.Fatalf("real states dropped: %v", steps)
	}
}

// A thread saved by a step before step_saves existed has no record, so the
// "Deleting" wording comes only from real pending-delete state: none, no
// label; a scheduled delete, "Deleting in".
func TestLegacyStepSavedThreadDeletingFollowsPendingState(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, delete: {enabled: true, undo_minutes: 60}}`)
	send := f.session()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	for _, path := range []string{"/", "/activity"} {
		if page := shown(send("GET", path, nil).Body.String()); !strings.Contains(page, "Deleting in") {
			t.Fatalf("%s: a pending delete does not say Deleting in: %s", path, page)
		}
	}
	if _, e := f.a.db.Exec("DELETE FROM builtin_workflow_runs"); e != nil {
		t.Fatal(e)
	}
	if _, e := f.a.db.Exec("DELETE FROM step_saves"); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"/", "/activity"} {
		if page := shown(send("GET", path, nil).Body.String()); strings.Contains(page, "Deleting") {
			t.Errorf("%s says Deleting for a saved thread with no pending delete: %s", path, page)
		}
	}
}
