//go:build !noslack && !windows

package web

import (
	"testing"
	"time"
)

// The undo window is never shorter than configured. Due times are whole
// seconds; a window that starts late in a second must not end early in one.
func TestBuiltinDeleteNeverBeforeUndoWindow(t *testing.T) {
	for _, offset := range []time.Duration{0, time.Nanosecond, 300 * time.Millisecond, 999 * time.Millisecond} {
		t.Run(offset.String(), func(t *testing.T) {
			f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 1}}`)
			f.react("white_check_mark", "UOWNER", true)
			f.react("wastebasket", "UOWNER", true)
			run := f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
			// Hold the worker: the runs below use a controlled clock.
			f.a.builtin.mu.Lock()
			defer f.a.builtin.mu.Unlock()
			entry, _ := f.a.Manager.Entry("fixture")
			snap, e := readSnapshot(f.a.ctx, entry.Workspace, builtinKey)
			if e != nil || snap == nil {
				t.Fatal(e)
			}
			s := run.Steps[stepDelete]
			*s = stepState{Status: statusPending}
			start := time.Now().Truncate(time.Second).Add(offset)
			at := func(now time.Time) { f.a.deleteStep(f.a.ctx, entry, builtinKey, run, snap, true, now) }
			at(start)
			end := start.Add(time.Minute)
			if s.Status != statusScheduled || time.Unix(s.Due, 0).Before(end) || !time.Unix(s.Due, 0).Before(end.Add(time.Second)) {
				t.Fatalf("scheduled at %s with a one-minute window, due %s: %+v", start, time.Unix(s.Due, 0), s)
			}
			at(end.Add(-time.Nanosecond))
			// The second the window ends in, seen before the window ends.
			if early := end.Truncate(time.Second); early.Before(end) {
				at(early)
			}
			if n := f.fake.Calls("chat.delete"); n != 0 || s.Status != statusScheduled {
				t.Fatalf("deleted before the window ended (%d calls): %+v", n, s)
			}
			at(time.Unix(s.Due, 0))
			if n := f.fake.Calls("chat.delete"); n != 1 || s.Status != statusDone {
				t.Fatalf("not deleted when the window ended (%d calls): %+v", n, s)
			}
		})
	}
}

func TestCeilSeconds(t *testing.T) {
	for d, want := range map[time.Duration]int64{0: 0, time.Nanosecond: 1, time.Second: 1, 1500 * time.Millisecond: 2, -1500 * time.Millisecond: -1, -time.Second: -1} {
		if got := ceilSeconds(d); got != want {
			t.Errorf("ceilSeconds(%s) = %d, want %d", d, got, want)
		}
	}
}
