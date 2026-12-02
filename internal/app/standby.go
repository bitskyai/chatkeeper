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
// of the same plugin listens for actions only (pluginapi.ActionListener): it
// captures nothing, and the host's action handlers already wait for capture
// and check everything again afterwards.
//
// Make before break, both ways: capture is stopped only once the stand-in's
// connection is open (the platform said hello), and the stand-in is closed
// only once the restarted runtime reports its own connection open (or
// standbyHandover later). At every moment one connection takes actions.
type standby struct{ cancel context.CancelFunc }

// standbyReady bounds how long a suspension waits for the stand-in.
var standbyReady = 15 * time.Second

const (
	// standbyHandover bounds how long a stand-in outlives its suspension
	// when the restarted runtime never reports a live connection.
	standbyHandover = 2 * time.Minute
	standbyPoll     = 100 * time.Millisecond
)

// errStandby: capture's connection is open and the stand-in's would not
// open, so stopping capture now would fail the actions sent meanwhile.
var errStandby = errors.New("the connection that keeps workflow steps arriving did not open")

// listenActions starts the stand-in for id, unless one is listening or the
// workspace takes no actions, and returns once it is open. If it does not
// open in time while capture's own connection is open, it is closed and
// errStandby returned: the caller tries again later. If capture has no
// connection either, there is nothing to keep and the stand-in keeps trying
// in the background. The caller holds reloadMu.
func (m *Manager) listenActions(id string) error {
	if m.standby[id] != nil || m.paused[id] {
		return nil
	}
	m.mu.Lock()
	r, closed := m.running[id], m.closed
	m.mu.Unlock()
	if closed || r == nil || r.Runtime == nil || r.Paused || !r.Entry.Workspace.WorkflowSteps || r.Runtime.Env.Actions == nil {
		return nil
	}
	capturing := r.Runtime.Health().RealtimeConnected
	ctx, cancel := context.WithCancel(m.ctx)
	sb := &standby{cancel: cancel}
	m.standby[id] = sb
	plugin, ws, env := r.Entry.Plugin, r.Entry.Workspace, r.Runtime.Env
	ready, exited := make(chan struct{}), make(chan struct{})
	var once sync.Once
	go func() {
		defer close(exited)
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
		if l, ok := s.(pluginapi.ActionListener); ok {
			_ = l.ListenActions(ctx, func() { once.Do(func() { close(ready) }) })
		}
	}()
	timer := time.NewTimer(standbyReady)
	defer timer.Stop()
	select {
	case <-ready:
		return nil
	case <-exited:
	case <-timer.C:
	case <-m.ctx.Done():
	}
	if !capturing && m.ctx.Err() == nil {
		select {
		case <-exited:
		default:
			slog.Warn("workflow step connection not open yet; capture had none either", "workspace", id)
			return nil
		}
	}
	delete(m.standby, id)
	cancel()
	if !capturing {
		return nil
	}
	slog.Warn("capture not suspended: workflow step connection did not open", "workspace", id)
	return errStandby
}

// handOver closes id's stand-in once capture's own connection is open again.
// A new suspension keeps it. The caller holds reloadMu.
func (m *Manager) handOver(id string) {
	sb := m.standby[id]
	if sb == nil || m.suspended[id] > 0 {
		return
	}
	go func() {
		deadline := time.Now().Add(standbyHandover)
		for {
			m.reloadMu.Lock()
			if m.standby[id] != sb || m.suspended[id] > 0 {
				// Closed already, or kept by a new suspension whose own
				// end hands it over.
				m.reloadMu.Unlock()
				return
			}
			m.mu.Lock()
			r, closed := m.running[id], m.closed
			m.mu.Unlock()
			if closed || r == nil || r.Runtime == nil || r.Paused || !time.Now().Before(deadline) || r.Runtime.Health().RealtimeConnected {
				delete(m.standby, id)
				m.reloadMu.Unlock()
				sb.cancel()
				return
			}
			m.reloadMu.Unlock()
			select {
			case <-m.ctx.Done():
				return
			case <-time.After(standbyPoll):
			}
		}
	}()
}
