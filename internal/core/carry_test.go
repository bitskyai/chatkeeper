package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

const liveTS = "100.000001"

// keyedSession lets a test hold the reads of one thread, and tell the reads
// of a check of all channels from those of the work about one thread.
type keyedSession struct {
	*fixtureSession
	mu sync.Mutex
	// hold, when set, is called by every Root read with its thread and
	// context; it may block.
	hold func(ctx context.Context, ts string)
	// stale makes the reads of a check of all channels see no reaction.
	stale atomic.Bool
	// failLive makes the reads of liveTS by work other than a check of all
	// channels fail; failed counts them.
	failLive atomic.Bool
	failed   atomic.Int64
}

func (s *keyedSession) setHold(f func(ctx context.Context, ts string)) {
	s.mu.Lock()
	s.hold = f
	s.mu.Unlock()
}
func (s *keyedSession) Root(ctx context.Context, ch, ts string) (pluginapi.Root, error) {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if hold != nil {
		hold(ctx, ts)
	}
	if e := ctx.Err(); e != nil {
		return pluginapi.Root{}, e
	}
	if ts == liveTS && s.failLive.Load() && !pluginapi.Sweep(ctx) {
		s.failed.Add(1)
		return pluginapi.Root{}, errors.New("synthetic live read failure")
	}
	if ts != liveTS {
		// Only liveTS has a saveable fixture: the others are not marked.
		return pluginapi.Root{TS: ts}, nil
	}
	if s.stale.Load() && pluginapi.Sweep(ctx) {
		return pluginapi.Root{TS: liveTS}, nil
	}
	return s.fixtureSession.Root(ctx, ch, ts)
}

func keyedRuntime(t *testing.T, s *keyedSession) *Runtime {
	t.Helper()
	r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
	r.Plugin = fixturePlugin{session: s, hooks: fixtureHooks{}}
	r.Workspace.PollInterval = time.Hour
	r.HookTimeout = time.Minute
	return r
}

func run(r *Runtime) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	return func() { cancel(); <-done }
}

// A reaction whose handling a delete's stop cuts short is handed to the
// next runtime with the others not handled yet, and saved by it, once; the
// stopped runtime had taken it off its queue (#148).
func TestEventCutShortHandledOnceAfterResume(t *testing.T) {
	s := &keyedSession{fixtureSession: &fixtureSession{mode: "poll"}}
	// History lists nothing: only the event can save the thread.
	s.failHistory.Store(true)
	a := keyedRuntime(t, s)
	var saved atomic.Int64
	count := func(k pluginapi.Key) {
		if k.RootTS == liveTS {
			saved.Add(1)
		}
	}
	a.OnCapture = count
	stop := run(a)
	waitFor(t, func() bool { return s.history.Load() > 0 && a.Queue.Len() == 0 })
	entered := make(chan struct{})
	var once sync.Once
	s.setHold(func(ctx context.Context, ts string) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
	})
	a.Deliver(pluginapi.Event{Channel: "CFIXTURE", RootTS: liveTS, Kind: "reaction"})
	<-entered
	stop()
	c := a.Carry()
	if !c.Ready || c.Lost || len(c.Pending) != 1 || c.Pending[0].RootTS != liveTS {
		t.Fatalf("carry: ready %v lost %v pending %+v", c.Ready, c.Lost, c.Pending)
	}
	s.setHold(nil)
	b := New(a.Workspace, a.Plugin, a.Env, a.Store)
	b.HookTimeout, b.StopTimeout, b.Backoff = a.HookTimeout, a.StopTimeout, a.Backoff
	b.OnCapture = count
	b.Resume(c, true)
	for _, e := range c.Pending {
		b.Deliver(e)
	}
	defer run(b)()
	waitFor(t, func() bool { return saved.Load() == 1 })
	waitFor(t, func() bool { return b.Queue.Len() == 0 && s.history.Load() > 1 })
	time.Sleep(50 * time.Millisecond)
	if n := saved.Load(); n != 1 {
		t.Fatalf("saved %d times", n)
	}
}

// A check of all channels whose reads take 30 s each (the platform asks to
// wait) does not hold back a new reaction: it is saved within 3 s.
func TestSlowCheckDoesNotHoldLiveReaction(t *testing.T) {
	s := &keyedSession{fixtureSession: &fixtureSession{mode: "poll"}}
	// The check reads the newer, unsaved thread first, slowly.
	s.extra.Store([]string{"900.000001"})
	slow := make(chan struct{}, 1)
	s.setHold(func(ctx context.Context, ts string) {
		if ts == liveTS || !pluginapi.Sweep(ctx) {
			return
		}
		select {
		case slow <- struct{}{}:
		default:
		}
		select {
		case <-time.After(30 * time.Second):
		case <-ctx.Done():
		}
	})
	r := keyedRuntime(t, s)
	captured := make(chan time.Time, 4)
	r.OnCapture = func(k pluginapi.Key) {
		if k.RootTS == liveTS {
			captured <- time.Now()
		}
	}
	defer run(r)()
	<-slow
	sent := time.Now()
	r.Deliver(pluginapi.Event{Channel: "CFIXTURE", RootTS: liveTS, Kind: "reaction"})
	select {
	case at := <-captured:
		if d := at.Sub(sent); d > 3*time.Second {
			t.Fatalf("saved after %v", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the reaction waited for the check")
	}
}

// A check reading a thread when a reaction on it arrives: the reaction is
// handled at once and saves the thread; what the check read before is
// dropped, not saved over it, and the thread is neither saved twice nor
// lost (left unmarked).
func TestCheckAndLiveReactionOnOneThread(t *testing.T) {
	s := &keyedSession{fixtureSession: &fixtureSession{mode: "poll"}}
	s.stale.Store(true)
	release := make(chan struct{})
	reading := make(chan struct{}, 1)
	s.setHold(func(ctx context.Context, ts string) {
		if ts != liveTS || !pluginapi.Sweep(ctx) {
			return
		}
		select {
		case reading <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	r := keyedRuntime(t, s)
	var saves, captures atomic.Int64
	r.OnArchive = func(k pluginapi.Key) {
		if k.RootTS == liveTS {
			saves.Add(1)
		}
	}
	r.OnCapture = func(k pluginapi.Key) {
		if k.RootTS == liveTS {
			captures.Add(1)
		}
	}
	stop := run(r)
	<-reading
	r.Deliver(pluginapi.Event{Channel: "CFIXTURE", RootTS: liveTS, Kind: "reaction"})
	waitFor(t, func() bool { return captures.Load() == 1 })
	close(release)
	waitFor(t, func() bool { return polled(r) })
	stop()
	if n := saves.Load(); n != 1 {
		t.Fatalf("saved %d times", n)
	}
	k := pluginapi.Key{Channel: "CFIXTURE", RootTS: liveTS}
	if snap, e := r.Store.Read(context.Background(), k); e != nil || snap == nil || len(snap.Messages) == 0 {
		t.Fatalf("thread not saved: %v", e)
	}
	if c := r.Carry(); !c.marked[k] {
		t.Fatal("the check's stale read unmarked the thread")
	}
}

// A check reading a thread when a reaction on it arrives whose capture
// fails: that failed capture saved nothing, so it does not overtake the
// check, which saves the thread itself; the check does not end with the
// thread unsaved (#149 review).
func TestCheckSavesThreadWhenLiveCaptureFails(t *testing.T) {
	s := &keyedSession{fixtureSession: &fixtureSession{mode: "poll"}}
	s.failLive.Store(true)
	release := make(chan struct{})
	reading := make(chan struct{}, 1)
	s.setHold(func(ctx context.Context, ts string) {
		if ts != liveTS || !pluginapi.Sweep(ctx) {
			return
		}
		select {
		case reading <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	r := keyedRuntime(t, s)
	var saves atomic.Int64
	r.OnArchive = func(k pluginapi.Key) {
		if k.RootTS == liveTS {
			saves.Add(1)
		}
	}
	stop := run(r)
	<-reading
	r.Deliver(pluginapi.Event{Channel: "CFIXTURE", RootTS: liveTS, Kind: "reaction"})
	waitFor(t, func() bool { return s.failed.Load() >= 1 })
	if saves.Load() != 0 {
		t.Fatal("saved before the check finished")
	}
	close(release)
	waitFor(t, func() bool { return polled(r) })
	stop()
	if n := saves.Load(); n != 1 {
		t.Fatalf("saved %d times", n)
	}
	k := pluginapi.Key{Channel: "CFIXTURE", RootTS: liveTS}
	if snap, e := r.Store.Read(context.Background(), k); e != nil || snap == nil || len(snap.Messages) == 0 {
		t.Fatalf("thread not saved after the live capture failed: %v", e)
	}
	if c := r.Carry(); !c.marked[k] {
		t.Fatal("thread not marked")
	}
	if _, failing := r.failures[k]; failing {
		t.Fatal("thread still reported failing after the check saved it")
	}
}

// polled reports whether a check of all channels has ended.
func polled(r *Runtime) bool {
	for _, a := range r.Activity() {
		if a.Kind == "poll" {
			return true
		}
	}
	return false
}
