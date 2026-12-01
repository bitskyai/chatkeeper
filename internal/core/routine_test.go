package core

import (
	"context"
	"slices"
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
	var calls, sweeps []bool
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
			sweeps = append(sweeps, pluginapi.Sweep(ctx))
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
	// Every read of a check, routine or not, is marked as one; the thread
	// asked for is not, so a plugin's reserve is there for it.
	part := []bool{true, true, true, true, false, true, true}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("read %d routine=%v: %v", i, calls[i], calls)
		}
		if sweeps[i] != part[i] {
			t.Fatalf("read %d part of a check=%v: %v", i, sweeps[i], sweeps)
		}
	}
}

// A thread whose read is refused during a check (a plugin out of calls for
// the minute) is read again later in the same check, so the check ends
// complete instead of leaving the rest to the timer.
func TestCheckReadsAFailedThreadAgain(t *testing.T) {
	s := &fixtureSession{mode: "poll", roots: 3}
	s.remove.Store(true)
	// All three threads are refused, then one of them once more.
	s.rootErrs.Store(4)
	synctest.Test(t, func(t *testing.T) {
		r := makeRuntime(t, s, fixtureHooks{})
		start := time.Now()
		if _, e := r.Backfill(context.Background(), s); e != nil {
			t.Fatal("the check ended incomplete:", e)
		}
		if got := s.rootCalls.Load(); got != 7 {
			t.Fatalf("reads: %d, want three threads and four further tries", got)
		}
		if waited := time.Since(start); waited != 2*sweepPause {
			t.Fatal("one pause before each round of further tries:", waited)
		}
		// Patience ends: the check says it is incomplete.
		s.rootErrs.Store(1000)
		start = time.Now()
		if _, e := r.Backfill(context.Background(), s); e == nil {
			t.Fatal("a check with failing threads was reported complete")
		}
		if waited := time.Since(start); waited != sweepPatience {
			t.Fatal("waited for failing threads:", waited)
		}
		// Threads that failed in the check before are not waited for again.
		start = time.Now()
		if _, e := r.Backfill(context.Background(), s); e == nil || time.Since(start) != 0 {
			t.Fatal("waited for threads known to fail:", e, time.Since(start))
		}
	})
}

// A reaction that arrives while a check of all channels is under way is
// read between two of its threads, not after the whole check.
func TestEventIsServedInsideACheck(t *testing.T) {
	var mu sync.Mutex
	var routine []bool
	s := &fixtureSession{mode: "poll", roots: 3}
	s.remove.Store(true)
	synctest.Test(t, func(t *testing.T) {
		r := makeRuntime(t, s, fixtureHooks{})
		r.Workspace.PollInterval = time.Hour
		sent := false
		s.onRoot = func(ctx context.Context) {
			mu.Lock()
			routine = append(routine, pluginapi.Routine(ctx))
			first := pluginapi.Routine(ctx) && !sent
			sent = sent || first
			mu.Unlock()
			if first {
				r.enqueue(pluginapi.Event{Channel: "CFIXTURE", RootTS: "100.000001", Kind: "reaction"})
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
		cancel()
		<-done
	})
	mu.Lock()
	defer mu.Unlock()
	want := []bool{false, false, false, true, false, true, true}
	if len(routine) != len(want) {
		t.Fatalf("reads: %v", routine)
	}
	for i := range want {
		if routine[i] != want[i] {
			t.Fatalf("read %d routine=%v: %v", i, routine[i], routine)
		}
	}
}

// A check reads the threads that are not saved yet before it reads the saved
// ones again, the newest first. A paced plugin sends the later reads of a
// check seconds apart; in no order, a thread somebody just marked could be
// the last of a dozen and was saved a quarter of a minute late.
func TestCheckReadsUnsavedThreadsFirst(t *testing.T) {
	var mu sync.Mutex
	var current []string
	var checks [][]string
	s := &fixtureSession{mode: "poll"}
	// A thread is read more than once when it is saved; the order is that
	// of the first read of each.
	s.onRootKey = func(ts string) {
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(current, ts) {
			current = append(current, ts)
		}
	}
	next := func() {
		mu.Lock()
		defer mu.Unlock()
		checks, current = append(checks, current), nil
	}
	synctest.Test(t, func(t *testing.T) {
		r := makeRuntime(t, s, fixtureHooks{})
		r.Workspace.PollInterval = time.Hour
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); r.Run(ctx) }()
		// The first check saves the one marked thread.
		time.Sleep(time.Second)
		synctest.Wait()
		next()
		// Three older threads are marked; the timer's next check finds them.
		s.extra.Store([]string{"098.000001", "099.000001", "097.000001"})
		r.SetSetupPolling(time.Now().Add(time.Minute))
		for s.history.Load() < 2 {
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		next()
		cancel()
		<-done
	})
	want := [][]string{
		{"100.000001"},
		// Those not saved yet, the newest first; then the saved one, though
		// it is the newest of all.
		{"099.000001", "098.000001", "097.000001", "100.000001"},
	}
	if len(checks) != 2 || !slices.Equal(checks[0], want[0]) || !slices.Equal(checks[1], want[1]) {
		t.Fatalf("threads were read in the order %v, want %v", checks, want)
	}
}

// A user scan must start during a background retry pause, rather than
// waiting for the background scan to exhaust its retry patience.
func TestCheckNowStartsDuringRetryPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &fixtureSession{mode: "poll"}
		s.remove.Store(true)
		s.rootErrs.Store(1000)
		r := makeRuntime(t, s, fixtureHooks{})
		r.Workspace.PollInterval = time.Hour
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); r.Run(ctx) }()
		time.Sleep(time.Second)
		synctest.Wait()
		// The initial scan has read history and is now retrying its failed root.
		if s.history.Load() != 1 || s.rootCalls.Load() == 0 {
			t.Fatal("background scan did not reach its retry pause")
		}
		var userRoutine, userSweep bool
		s.onHistory = func(ctx context.Context) {
			userRoutine, userSweep = pluginapi.Routine(ctx), pluginapi.Sweep(ctx)
		}
		started := time.Now()
		answered := make(chan CheckReport, 1)
		go func() { answered <- r.CheckNow(ctx) }()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		select {
		case report := <-answered:
			if userRoutine || userSweep {
				t.Errorf("user scan used background call budget: routine=%v sweep=%v", userRoutine, userSweep)
			}
			if report.Started.Sub(started) > time.Second || len(report.Channels) != 1 {
				t.Fatalf("user scan did not start promptly: %+v", report)
			}
		default:
			t.Error("Check now waited behind background retries")
		}
		cancel()
		<-done
	})
}
