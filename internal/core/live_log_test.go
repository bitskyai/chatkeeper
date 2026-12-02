package core

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *logBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// liveSession reports a live connection the test opens, closes and fails.
type liveSession struct {
	*fixtureSession
	mu      sync.Mutex
	up      bool
	failure string
}

func (s *liveSession) set(up bool, failure string) {
	s.mu.Lock()
	s.up, s.failure = up, failure
	s.mu.Unlock()
}
func (s *liveSession) RealtimeStatus() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.up, s.failure
}
func (s *liveSession) RealtimeFailure() pluginapi.LiveFailure {
	s.mu.Lock()
	defer s.mu.Unlock()
	return pluginapi.LiveFailure{Text: s.failure}
}

// Without a live connection the log says so once, however often the
// session restarts.
func TestNoLiveConnectionWarnsOnce(t *testing.T) {
	out := &logBuffer{}
	s := &fixtureSession{mode: "poll"}
	r := makeRuntime(t, s, fixtureHooks{})
	r.Env.Log = slog.New(slog.NewJSONHandler(out, nil))
	for range 2 {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); r.Run(ctx) }()
		waitFor(t, func() bool { return r.Health().State == "running" && s.history.Load() > 0 })
		cancel()
		<-done
	}
	const want = "no app token: workflow steps and instant capture are off"
	if n := strings.Count(out.String(), want); n != 1 {
		t.Fatalf("%q logged %d times: %s", want, n, out.String())
	}
	if !strings.Contains(out.String(), `"level":"WARN"`) || strings.Contains(out.String(), "live connection open") {
		t.Fatal(out.String())
	}
}

// The log names the live connection opening, and why it cannot.
func TestLiveConnectionLogged(t *testing.T) {
	out := &logBuffer{}
	s := &liveSession{fixtureSession: &fixtureSession{}}
	r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
	r.Plugin = fixturePlugin{session: s, hooks: fixtureHooks{}}
	r.Env.Log = slog.New(slog.NewJSONHandler(out, nil))
	s.set(false, "the token was not accepted")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	waitFor(t, func() bool { return r.Health().RealtimeFailure.Text == "the token was not accepted" })
	waitFor(t, func() bool {
		return strings.Contains(out.String(), `"level":"WARN","msg":"live connection failed","workspace":"fixture","detail":"the token was not accepted"`)
	})
	if strings.Contains(out.String(), "live connection open") || strings.Contains(out.String(), "no app token") {
		t.Fatal(out.String())
	}
	s.set(true, "")
	waitFor(t, func() bool {
		return strings.Contains(out.String(), `"level":"INFO","msg":"live connection open","workspace":"fixture"`)
	})
	if h := r.Health(); !h.RealtimeConnected || h.RealtimeFailure.Text != "" {
		t.Fatalf("%+v", h)
	}
	if n := strings.Count(out.String(), "live connection failed"); n != 1 {
		t.Fatalf("failure logged %d times", n)
	}
}

// A live connection that opens while the session's first check is still
// reading saved threads (slowly, when the platform asks to wait) is reported
// open at once, not when the check ends: the host keeps its actions-only
// connection open until capture's own is reported open, and that one drops
// every other event, a new reaction among them.
func TestLiveConnectionReportedDuringCheck(t *testing.T) {
	out := &logBuffer{}
	release := make(chan struct{})
	reading := make(chan struct{}, 1)
	s := &liveSession{fixtureSession: &fixtureSession{roots: 40}}
	s.onRoot = func(ctx context.Context) {
		select {
		case reading <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
	r.Plugin = fixturePlugin{session: s, hooks: fixtureHooks{}}
	r.HookTimeout = time.Minute
	r.Env.Log = slog.New(slog.NewJSONHandler(out, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	defer func() { cancel(); close(release); <-done }()
	<-reading
	s.set(true, "")
	waitFor(t, func() bool { return r.Health().RealtimeConnected })
	waitFor(t, func() bool { return strings.Contains(out.String(), `"msg":"live connection open"`) })
	if n := s.rootCalls.Load(); n != 1 {
		t.Fatalf("the check moved on (%d reads); the test must observe it mid-read", n)
	}
}
