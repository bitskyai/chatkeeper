package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var interruptKey = pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"}

// Stopping the runtime while it reads a thread on request is reported as an
// interruption, never as the cancelled context it is (#131).
func TestArchiveNowInterruptedByStop(t *testing.T) {
	s := &fixtureSession{mode: "poll"}
	s.remove.Store(true)
	r := makeRuntime(t, s, fixtureHooks{})
	r.active["CFIXTURE"], r.channelsRead = true, true
	ctx, cancel := context.WithCancel(context.Background())
	s.onRoot = func(context.Context) { cancel() }
	req := archiveRequest{ctx: context.Background(), key: interruptKey, done: make(chan archiveResult, 1)}
	_ = r.archiveNow(ctx, s, req)
	if res := <-req.done; !errors.Is(res.err, ErrInterrupted) || errors.Is(res.err, context.Canceled) {
		t.Fatal(res.err)
	}
}

// A request the runtime never took ends when its caller learns the runtime
// is gone, not at the end of its own time.
func TestArchiveNowNotTakenEndsWithRuntime(t *testing.T) {
	s := &fixtureSession{mode: "poll"}
	r := makeRuntime(t, s, fixtureHooks{})
	r.state("running", "")
	ctx, cancel := context.WithCancelCause(context.Background())
	time.AfterFunc(10*time.Millisecond, func() { cancel(Interrupted("capture stopped")) })
	if _, e := r.ArchiveNow(ctx, interruptKey); !errors.Is(e, ErrInterrupted) {
		t.Fatal(e)
	}
	for state, want := range map[string]bool{"starting": true, "stopped": true, "failed": false, "quarantined": false} {
		r.state(state, "")
		if _, e := r.ArchiveNow(context.Background(), interruptKey); e == nil || errors.Is(e, ErrInterrupted) != want {
			t.Fatal(state, e)
		}
	}
}

// Before a session's first check names the channels, a request is put off,
// not refused as outside them.
func TestArchiveNowBeforeChannelsAreRead(t *testing.T) {
	s := &fixtureSession{mode: "poll"}
	r := makeRuntime(t, s, fixtureHooks{})
	for _, read := range []bool{false, true} {
		r.channelsRead = read
		req := archiveRequest{ctx: context.Background(), key: interruptKey, done: make(chan archiveResult, 1)}
		_ = r.archiveNow(context.Background(), s, req)
		res := <-req.done
		if errors.Is(res.err, ErrInterrupted) == read || errors.Is(res.err, ErrNotCaptured) != read {
			t.Fatal(read, res.err)
		}
	}
}
