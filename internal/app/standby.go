package app

import (
	"context"
	"fmt"
	"log/slog"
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
// The stand-in is started without waiting for it, so a suspension takes as
// long as before, and it is closed only once the restarted runtime reports
// its own connection open (or standbyHandover later), so the gap between
// them does not depend on how long that restart takes.
type standby struct{ cancel context.CancelFunc }

const (
	// standbyHandover bounds how long a stand-in outlives its suspension
	// when the restarted runtime never reports a live connection.
	standbyHandover = 2 * time.Minute
	standbyPoll     = 100 * time.Millisecond
)

// listenActions starts the stand-in for id unless one is listening or the
// workspace takes no actions. The caller holds reloadMu.
func (m *Manager) listenActions(id string) {
	if m.standby[id] != nil || m.paused[id] {
		return
	}
	m.mu.Lock()
	r, closed := m.running[id], m.closed
	m.mu.Unlock()
	if closed || r == nil || r.Runtime == nil || r.Paused || !r.Entry.Workspace.WorkflowSteps || r.Runtime.Env.Actions == nil {
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.standby[id] = &standby{cancel: cancel}
	plugin, ws, env := r.Entry.Plugin, r.Entry.Workspace, r.Runtime.Env
	go func() {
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
			_ = l.ListenActions(ctx)
		}
	}()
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
