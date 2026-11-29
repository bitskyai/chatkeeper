package core

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// Missing the temporary timer leaves history at one; a leaked lease keeps it
// increasing after the page stops sending heartbeats.
func TestSetupPollingRunsEveryFiveSecondsAndExpires(t *testing.T) {
	s := &fixtureSession{mode: "poll"}
	s.remove.Store(true)
	synctest.Test(t, func(t *testing.T) {
		r := makeRuntime(t, s, fixtureHooks{})
		r.Workspace.PollInterval = time.Hour
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); r.Run(ctx) }()
		r.SetSetupPolling(time.Now().Add(12 * time.Second))
		time.Sleep(time.Second)
		synctest.Wait()
		before := s.history.Load()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := s.history.Load(); got != before+2 {
			t.Fatalf("five-second checks: got %d, started at %d", got, before)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := s.history.Load(); got != before+2 {
			t.Fatalf("expired lease still polls: %d", got)
		}
		r.SetSetupPolling(time.Now().Add(time.Minute))
		r.SetSetupPolling(time.Time{})
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := s.history.Load(); got != before+2 {
			t.Fatalf("finished setup still polls: %d", got)
		}
		cancel()
		<-done
	})
}
