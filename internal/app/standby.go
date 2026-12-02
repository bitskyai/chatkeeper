package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A delete suspends capture, which stops the workspace's session and with it
// the live connection actions arrive on. An action the platform cannot
// deliver is failed by the platform in its own words and never reaches the
// host. So while a workspace that runs actions is suspended, a second session
// of the same plugin listens for actions (pluginapi.ActionListener). It
// captures nothing itself: the other events it receives are kept and handed
// to capture when it runs again (carry.go), and the host's action handlers
// already wait for capture and check everything again afterwards.
//
// Invariant (#138, #140): once a workspace that takes actions has a
// connection the platform said hello on, one such connection is open at
// every moment. Capture is stopped only while capture has none, or while a
// stand-in is open now (checked on every suspension, not only the first);
// the stand-in is closed only once the restarted runtime reports its own
// connection open. Nothing is closed because time passed.
type standby struct {
	ctx    context.Context
	cancel context.CancelFunc
	exited chan struct{}
	// hello is signalled each time the platform says hello.
	hello chan struct{}

	mu      sync.Mutex
	session pluginapi.Session
	greeted bool
	// handing is set while a handOver goroutine watches it; reloadMu.
	handing bool
}

// open reports whether the stand-in has a connection the platform said
// hello on right now; one that dropped and is reconnecting is not open.
func (sb *standby) open() bool {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	if !sb.greeted {
		return false
	}
	if r, ok := sb.session.(pluginapi.RealtimeReporter); ok {
		connected, _ := r.RealtimeStatus()
		return connected
	}
	return true
}

// standbyReady bounds how long a suspension waits for the stand-in.
var standbyReady = 15 * time.Second

var (
	// standbyNow and standbyHandover only time the warning about a
	// restarted runtime that has not connected yet; tests replace them.
	standbyNow      = time.Now
	standbyHandover = 2 * time.Minute
	standbyPoll     = 100 * time.Millisecond
)

// standbyCheck is how often a waiting suspension looks at the stand-in.
const standbyCheck = 50 * time.Millisecond

// ErrStandby: capture's connection is open and no stand-in connection is,
// so stopping capture now would fail the actions sent meanwhile. Nothing
// was stopped; the caller tries again later.
var ErrStandby = errors.New("the connection that keeps workflow steps arriving is not open")

// listenActions makes sure a stand-in connection is open for id before
// capture is stopped, unless the workspace takes no actions. An existing
// stand-in is checked again: it may be reconnecting. It waits up to
// standbyReady. If none is open by then while capture's own connection is,
// ErrStandby is returned and capture keeps running. If capture has no
// connection either, there is nothing to keep: the stand-in keeps trying in
// the background. The caller holds reloadMu.
func (m *Manager) listenActions(id string) error {
	if m.paused[id] {
		return nil
	}
	m.mu.Lock()
	r, closed := m.running[id], m.closed
	m.mu.Unlock()
	if closed || r == nil || r.Runtime == nil || r.Paused || !r.Entry.Workspace.WorkflowSteps || r.Runtime.Env.Actions == nil {
		return nil
	}
	sb := m.standby[id]
	if sb == nil {
		sb = m.startStandby(id, r)
	}
	timer := time.NewTimer(standbyReady)
	defer timer.Stop()
	for !sb.open() {
		select {
		case <-sb.hello:
			continue
		case <-sb.exited:
		case <-timer.C:
		case <-m.ctx.Done():
		case <-time.After(standbyCheck):
			continue
		}
		break
	}
	if sb.open() {
		return nil
	}
	exited := false
	select {
	case <-sb.exited:
		exited = true
	default:
	}
	// Decide on capture's state now, not before the wait.
	capturing := r.Runtime.Health().RealtimeConnected && m.ctx.Err() == nil
	if !capturing && !exited {
		slog.Warn("workflow step connection not open yet; capture had none either", "workspace", id)
		return nil
	}
	if m.suspended[id] == 0 || exited {
		// No suspension relies on it: capture's connection is the one.
		delete(m.standby, id)
		sb.cancel()
	}
	if !capturing {
		return nil
	}
	slog.Warn("capture not suspended: workflow step connection is not open", "workspace", id)
	return ErrStandby
}

func (m *Manager) startStandby(id string, r *Running) *standby {
	ctx, cancel := context.WithCancel(m.ctx)
	sb := &standby{ctx: ctx, cancel: cancel, exited: make(chan struct{}), hello: make(chan struct{}, 1)}
	m.standby[id] = sb
	plugin, ws, env := r.Entry.Plugin, r.Entry.Workspace, r.Runtime.Env
	go func() {
		defer close(sb.exited)
		defer func() {
			if v := recover(); v != nil {
				slog.Error("action listener panicked", "workspace", id, "panic", pluginapi.Redact(fmt.Sprint(v)))
			}
		}()
		s, e := plugin.NewSession(ctx, ws, env)
		if e != nil {
			return
		}
		defer func() {
			c, done := context.WithTimeout(context.Background(), 5*time.Second)
			defer done()
			_ = s.Stop(c)
		}()
		sb.mu.Lock()
		sb.session = s
		sb.mu.Unlock()
		if l, ok := s.(pluginapi.ActionListener); ok {
			// Every other event goes where capture's would: to the
			// runtime, or kept for its return (carry.go).
			sink := func(e pluginapi.Event) bool {
				m.mu.Lock()
				defer m.mu.Unlock()
				m.deliverLocked(id, e)
				return true
			}
			_ = l.ListenActions(ctx, sink, func() {
				sb.mu.Lock()
				sb.greeted = true
				sb.mu.Unlock()
				select {
				case sb.hello <- struct{}{}:
				default:
				}
			})
		}
	}()
	return sb
}

// handOver closes id's stand-in once capture's own connection is open
// again, however long that takes. A new suspension keeps it. The caller
// holds reloadMu.
func (m *Manager) handOver(id string) {
	sb := m.standby[id]
	if sb == nil || sb.handing || m.suspended[id] > 0 {
		return
	}
	sb.handing = true
	now, poll, warnAfter := standbyNow, standbyPoll, standbyHandover
	go func() {
		since, warned := now(), false
		for {
			m.reloadMu.Lock()
			if m.standby[id] != sb || m.suspended[id] > 0 {
				// Closed already, or kept by a new suspension whose own
				// end hands it over.
				sb.handing = false
				m.reloadMu.Unlock()
				return
			}
			m.mu.Lock()
			r, closed := m.running[id], m.closed
			m.mu.Unlock()
			if closed || r == nil || r.Runtime == nil || r.Paused || !r.Entry.Workspace.WorkflowSteps || r.Runtime.Health().RealtimeConnected {
				delete(m.standby, id)
				m.reloadMu.Unlock()
				sb.cancel()
				return
			}
			m.reloadMu.Unlock()
			if !warned && now().Sub(since) >= warnAfter {
				warned = true
				slog.Warn("capture's connection is not open yet; the workflow step connection stays open", "workspace", id)
			}
			select {
			case <-sb.ctx.Done():
				return
			case <-time.After(poll):
			}
		}
	}()
}
