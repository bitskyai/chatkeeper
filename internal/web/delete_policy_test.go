//go:build !noslack && !windows

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// policyChanges edits one deletion setting in the fixture configuration.
// Each must call off a delete authorized under the previous settings.
var policyChanges = []struct{ name, from, to string }{
	{"minimum age tightened", "cleanup: {enabled: true,", "cleanup: {enabled: true, min_age_hours: 1000000,"},
	{"cleanup owner added", "owners: [UOWNER],", "owners: [UOWNER, UOTHER],"},
	{"approval reaction changed", "reactions: [wastebasket]}", "reactions: [wastebasket, inbox_tray]}"},
	{"delete authors: own only", "cleanup: {enabled: true,", "cleanup: {enabled: true, own_only: true,"},
	{"delete authors: others allowed", "cleanup: {enabled: true,", "cleanup: {enabled: true, allow_others: true,"},
	{"scope gate changed", "cleanup: {enabled: true,", "cleanup: {enabled: true, scope: messages,"},
	{"archive trigger changed", "reactions: [white_check_mark], match: any", "reactions: [white_check_mark, inbox_tray], match: any"},
	{"cleanup turned off", "cleanup: {enabled: true,", "cleanup: {enabled: false,"},
}

// editConfig applies one change to the fixture's configuration on disk and
// reloads it, so the running entry differs from the one a job holds.
func (f *builtinFixture) editConfig(from, to string) {
	f.t.Helper()
	p := filepath.Join(f.home, "config.yaml")
	b, e := os.ReadFile(p)
	if e != nil {
		f.t.Fatal(e)
	}
	next := strings.Replace(string(b), from, to, 1)
	if next == string(b) {
		f.t.Fatalf("config change %q not applied", from)
	}
	if e := os.WriteFile(p, []byte(next), 0600); e != nil {
		f.t.Fatal(e)
	}
	if e := f.a.Manager.Reload(); e != nil {
		f.t.Fatal(e)
	}
	f.waitConnected()
}

// A workflow-builder Delete step authorized under one configuration deletes
// nothing when any deletion setting changed before chat.delete.
func TestBuilderDeleteRevalidatesPolicy(t *testing.T) {
	cases := append([]struct{ name, from, to string }{
		{"unchanged", "", ""},
		{"built-in mode", "workflow: {mode: builder}", "workflow: {delete: {enabled: true}}"},
	}, policyChanges...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuiltinFixture(t, `{mode: builder}`)
			f.react("white_check_mark", "UOWNER", true)
			f.react("wastebasket", "UOWNER", true)
			f.waitArchived()
			entry, _ := f.a.Manager.Entry("fixture")
			if tc.from != "" {
				f.editConfig(tc.from, tc.to)
			}
			_, e := f.a.deleteAction(f.a.ctx, entry, pluginapi.ActionRequest{Thread: builtinKey, Actor: "UOWNER", VerifiedActor: "UOWNER", Access: memberAccess{}})
			n := f.fake.Calls("chat.delete")
			if tc.from == "" {
				if e != nil || n == 0 {
					t.Fatal("control delete did not run", e, n)
				}
				return
			}
			if n != 0 {
				t.Fatalf("deleted under changed settings (%d calls): %v", n, e)
			}
			if e == nil || !strings.Contains(e.Error(), "settings changed") {
				t.Fatal("error", e)
			}
		})
	}
}

// The built-in Delete step uses the same revalidation: a job holding the
// previous configuration deletes nothing after any deletion setting changed.
func TestBuiltinDeleteRevalidatesPolicy(t *testing.T) {
	cases := append([]struct{ name, from, to string }{
		{"unchanged", "", ""},
		{"builder mode", "workflow: {delete: {enabled: true, undo_minutes: 10}}", "workflow: {mode: builder}"},
		{"delete step off", "delete: {enabled: true,", "delete: {enabled: false,"},
		{"approval anywhere in the thread", "delete: {enabled: true,", "delete: {enabled: true, in_thread: true,"},
		{"marker added", "delete: {enabled: true,", "delete: {enabled: true, marker: hourglass_flowing_sand,"},
	}, policyChanges...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 10}}`)
			f.react("white_check_mark", "UOWNER", true)
			f.react("wastebasket", "UOWNER", true)
			run := f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
			// Hold the worker so only the in-flight job below runs.
			f.a.builtin.mu.Lock()
			defer f.a.builtin.mu.Unlock()
			entry, _ := f.a.Manager.Entry("fixture")
			snap, e := readSnapshot(f.a.ctx, entry.Workspace, builtinKey)
			if e != nil || snap == nil {
				t.Fatal(e)
			}
			if tc.from != "" {
				f.editConfig(tc.from, tc.to)
			}
			s := run.Steps[stepDelete]
			s.Due = time.Now().Add(-time.Second).Unix()
			f.a.deleteStep(f.a.ctx, entry, builtinKey, run, snap, true, time.Now())
			n := f.fake.Calls("chat.delete")
			if tc.from == "" {
				if s.Status != statusDone || n == 0 {
					t.Fatal("control delete did not run", s, n)
				}
				return
			}
			if n != 0 || s.Status == statusDone {
				t.Fatalf("deleted under changed settings (%d calls): %+v", n, s)
			}
			// With Delete still on, the delete stays due and the next run
			// checks it under the new settings; otherwise it is called off.
			stillOn := tc.name != "builder mode" && tc.name != "delete step off"
			if stillOn && (s.Status != statusScheduled || s.Error != "") {
				t.Fatalf("not left due for a check under the new settings: %+v", s)
			}
			if !stillOn && (s.Status != statusWaiting || s.Error != errWorkflowChanged.Error()) {
				t.Fatalf("not called off as a settings change: %+v", s)
			}
		})
	}
}

func TestRevalidateDeletionUnknownWorkspace(t *testing.T) {
	f := newBuiltinFixture(t, `{mode: builder}`)
	if e := f.a.revalidateDeletion(pluginapi.Workspace{ID: "missing"}); !errors.Is(e, errWorkflowChanged) {
		t.Fatal(e)
	}
}

// memberAccess reports every user as a member of every channel.
type memberAccess struct{}

func (memberAccess) Member(context.Context, string, string) (bool, error)    { return true, nil }
func (memberAccess) MemberNow(context.Context, string, string) (bool, error) { return true, nil }
