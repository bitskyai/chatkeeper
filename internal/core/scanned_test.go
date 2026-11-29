package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type failingHistory struct{ *pollSession }

func (s failingHistory) History(context.Context, string, string) ([]pluginapi.RootRef, error) {
	return nil, errors.New("history unavailable")
}

// OnScanned reports a channel only after it was read completely from the
// start without a failure; the host uses it to tell reactions made before a
// rule from new ones.
func TestOnScannedOnlyAfterCompleteRead(t *testing.T) {
	s := &pollSession{fixtureSession: &fixtureSession{mode: "poll"}, name: "mark"}
	r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
	// Far enough after the root that an incremental poll reads only
	// the recent window.
	now := time.Unix(100+3*86400, 0)
	r.Env.Now = func() time.Time { return now }
	scanned := []string{}
	r.OnScanned = func(ch, _ string, _ Scan) { scanned = append(scanned, ch) }
	if _, e := r.Backfill(context.Background(), failingHistory{s}); e == nil || len(scanned) != 0 {
		t.Fatal("a failed read reported the channel scanned", scanned, e)
	}
	s.marked.Store(true)
	if _, e := r.Backfill(context.Background(), s); e != nil || len(scanned) != 1 || scanned[0] == "" {
		t.Fatal("complete read not reported", scanned, e)
	}
	keys, _ := r.Store.Keys(context.Background())
	if len(keys) != 1 {
		t.Fatal("the marked root must be stored before the channel is reported", keys)
	}
	now = now.Add(2 * time.Minute)
	if _, e := r.Backfill(context.Background(), s); e != nil || len(scanned) != 1 {
		t.Fatal("an incremental poll reported a complete read", scanned, e)
	}
}

// A thread stored with gaps may hide an old reaction on a message not read
// yet: its channel is not reported scanned until a full pass stores it
// whole.
func TestOnScannedWaitsForGaps(t *testing.T) {
	s := &pollSession{fixtureSession: &fixtureSession{mode: "poll"}, name: "mark"}
	src, e := storage.Open("../storage/testdata/golden")
	if e != nil {
		t.Fatal(e)
	}
	whole, e := src.Read(context.Background(), pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"})
	_ = src.Close()
	if e != nil || whole == nil {
		t.Fatal(e)
	}
	gapped := *whole
	gapped.Manifest.Gaps = []pluginapi.Gap{{Kind: "message", ID: "100.000002", Reason: "not readable"}}
	if gapped, e = storage.Prepare(gapped); e != nil {
		t.Fatal(e)
	}
	s.snapshot = &gapped
	s.marked.Store(true)
	r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
	now := time.Unix(100+3*86400, 0)
	r.Env.Now = func() time.Time { return now }
	scanned := []string{}
	r.OnScanned = func(ch, _ string, _ Scan) { scanned = append(scanned, ch) }
	if _, e := r.Backfill(context.Background(), s); e != nil || len(scanned) != 0 {
		t.Fatal("a channel with a gapped thread was reported scanned", scanned, e)
	}
	s.snapshot = whole
	now = now.Add(2 * time.Hour)
	if _, e := r.Backfill(context.Background(), s); e != nil || len(scanned) != 1 {
		t.Fatal("the repaired channel was not reported", scanned, e)
	}
}

// The runtime reports its capture view before a scan archives anything,
// and scans report the same view: polling sees first messages only.
func TestOnViewBeforeArchive(t *testing.T) {
	for _, mode := range []string{"poll", "socket"} {
		t.Run(mode, func(t *testing.T) {
			s := &pollSession{fixtureSession: &fixtureSession{mode: mode}, name: "mark"}
			s.marked.Store(true)
			r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
			r.Env.Now = func() time.Time { return time.Unix(100+3*86400, 0) }
			want := ViewRoots
			if mode != "poll" {
				want = ViewThreads
			}
			events := []string{}
			r.OnView = func(v string) { events = append(events, "view:"+v) }
			r.OnArchive = func(pluginapi.Key) { events = append(events, "archive") }
			r.OnScanned = func(_, v string, _ Scan) { events = append(events, "scanned:"+v) }
			if _, e := r.Backfill(context.Background(), s); e != nil {
				t.Fatal(e)
			}
			if len(events) < 3 || events[0] != "view:"+want || events[1] != "archive" || events[len(events)-1] != "scanned:"+want {
				t.Fatal("view not reported before the scan archived", events)
			}
		})
	}
}

// A complete scan reports the threads it saw approved, on the root and,
// when approvals anywhere in the thread count and the host still baselines
// the channel, on replies; those threads are not archived (only the
// trigger archives), so the host baselines them before arming.
func TestOnScannedReportsApprovals(t *testing.T) {
	for _, tc := range []struct {
		name               string
		root, reply, unarm bool
		want               int
		repliesRead        bool
	}{
		{"root", true, false, true, 1, true},
		{"reply", false, true, true, 1, true},
		{"reply, channel armed", false, true, false, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &pollSession{fixtureSession: &fixtureSession{mode: "poll"}, name: "bin", replyMarked: tc.reply}
			s.marked.Store(tc.root)
			r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
			r.Workspace.Cleanup.Approval = &pluginapi.Trigger{Reactions: []string{"bin"}, Who: "owner", Owners: []string{"UOWNER"}}
			r.Workspace.Workflow.Delete.Enabled, r.Workspace.Workflow.Delete.InThread = true, true
			r.Env.Now = func() time.Time { return time.Unix(100+3*86400, 0) }
			r.Unbaselined = func(string) bool { return tc.unarm }
			var got *Scan
			r.OnScanned = func(_, _ string, scan Scan) { got = &scan }
			if _, e := r.Backfill(context.Background(), s); e != nil || got == nil {
				t.Fatal("not scanned", e)
			}
			if len(got.Approved) != tc.want || got.RepliesRead != tc.repliesRead {
				t.Fatal("scan", got)
			}
			if tc.want == 1 && got.Approved[0] != (pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"}) {
				t.Fatal("key", got.Approved)
			}
			if keys, _ := r.Store.Keys(context.Background()); len(keys) != 0 {
				t.Fatal("an approval alone archived a thread", keys)
			}
		})
	}
}
