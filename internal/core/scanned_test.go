package core

import (
	"context"
	"errors"
	"testing"
	"time"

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
	r.OnScanned = func(ch string) { scanned = append(scanned, ch) }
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
