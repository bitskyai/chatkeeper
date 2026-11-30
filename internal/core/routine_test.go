package core

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The first check of a session is waited for (it tells threads marked
// before a workflow from those marked after), so it is not routine; the
// checks the timer starts are, and a plugin may pace them.
func TestTimerChecksAreRoutineAndTheFirstIsNot(t *testing.T) {
	var mu sync.Mutex
	var routine []bool
	s := &fixtureSession{mode: "poll"}
	s.remove.Store(true)
	s.onHistory = func(ctx context.Context) {
		mu.Lock()
		routine = append(routine, pluginapi.Routine(ctx))
		mu.Unlock()
	}
	synctest.Test(t, func(t *testing.T) {
		r := makeRuntime(t, s, fixtureHooks{})
		r.Workspace.PollInterval = time.Hour
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); r.Run(ctx) }()
		r.SetSetupPolling(time.Now().Add(12 * time.Second))
		time.Sleep(11 * time.Second)
		synctest.Wait()
		cancel()
		<-done
	})
	mu.Lock()
	defer mu.Unlock()
	if len(routine) != 3 || routine[0] || !routine[1] || !routine[2] {
		t.Fatalf("first check and two timer checks were routine: %v", routine)
	}
}

// A deletion that is due asks for a fresh capture of its thread. A check of
// all channels that is under way serves it between two threads, as work that
// is not routine: it does not wait for the whole check.
func TestArchiveNowIsServedInsideACheck(t *testing.T) {
	var mu sync.Mutex
	var calls []bool
	asked := false
	s := &fixtureSession{mode: "poll", roots: 3}
	s.remove.Store(true)
	synctest.Test(t, func(t *testing.T) {
		r := makeRuntime(t, s, fixtureHooks{})
		r.Workspace.PollInterval = time.Hour
		answered := make(chan error, 1)
		s.onRoot = func(ctx context.Context) {
			routine := pluginapi.Routine(ctx)
			mu.Lock()
			calls = append(calls, routine)
			first := routine && !asked
			asked = asked || first
			mu.Unlock()
			if first {
				// While the timer's check reads its first thread, a
				// capture is asked for; it waits to be taken.
				go func() {
					_, e := r.ArchiveNow(context.Background(), pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"})
					answered <- e
				}()
				time.Sleep(time.Millisecond)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); r.Run(ctx) }()
		time.Sleep(time.Second)
		r.SetSetupPolling(time.Now().Add(6 * time.Second))
		time.Sleep(6 * time.Second)
		synctest.Wait()
		select {
		case <-answered:
		default:
			t.Fatal("the capture that was asked for got no answer")
		}
		cancel()
		<-done
	})
	mu.Lock()
	defer mu.Unlock()
	// The first check (not routine) reads three threads; the timer's check
	// reads one, then the asked-for thread (not routine), then its other two.
	want := []bool{false, false, false, true, false, true, true}
	if len(calls) != len(want) {
		t.Fatalf("reads: %v", calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("read %d routine=%v: %v", i, calls[i], calls)
		}
	}
}
