package app

import (
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A delete suspends capture for seconds; the runtime that resumes it takes
// over from the one that stopped (#148):
//
//   - No event is lost. The events the stopped runtime had not handled, and
//     those the stand-in connection receives meanwhile (standby.go), are
//     kept and handed to the next runtime, or straight to a running one.
//     The plugin hands each platform event on once, whichever connection
//     received it.
//   - The next runtime knows what the last one knew. When the stand-in was
//     open for the whole suspension, nothing was missed: its first check
//     reads only what is new, in seconds, instead of every saved thread
//     again, which took minutes after every delete. Otherwise (a pause, no
//     stand-in, a stand-in that reconnected, too many events) the first
//     check reads everything, as after any start.

// maxHeld bounds the events kept for one workspace; beyond it the next
// runtime checks everything.
const maxHeld = 1024

type carried struct {
	settings [32]byte
	carry    *core.Carry
}

type held struct {
	events []pluginapi.Event
	// lossy: an event may have been missed since capture stopped.
	lossy bool
}

// deliverLocked hands e to id's capture runtime when one runs, and keeps it
// for the next one otherwise. A {Kind: "backfill"} event says events may
// have been missed. The caller holds m.mu.
func (m *Manager) deliverLocked(id string, e pluginapi.Event) {
	if m.closed {
		return
	}
	if r := m.running[id]; r != nil && r.Runtime != nil && !r.Paused && !r.Suspended {
		r.Runtime.Deliver(e)
		return
	}
	h := m.held[id]
	if h == nil {
		h = &held{}
		m.held[id] = h
	}
	if e.Kind == "backfill" || len(h.events) >= maxHeld {
		h.lossy = true
		return
	}
	h.events = append(h.events, e)
}

// keep records what r, just stopped, knew and hands on the events it had
// not handled. Nothing is missed only when it stopped for a suspension
// while the stand-in connection is open. The caller holds reloadMu.
func (m *Manager) keep(id string, r *Running) {
	if r.Paused || r.Suspended || r.Runtime == nil {
		return
	}
	c := r.Runtime.Carry()
	m.carry[id] = carried{settings: r.settings, carry: c}
	sb := m.standby[id]
	covered := m.suspended[id] > 0 && !m.paused[id] && sb != nil && sb.open() && !c.Lost
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.held[id]
	if h == nil {
		h = &held{}
		m.held[id] = h
	}
	h.lossy = h.lossy || !covered
	for _, e := range c.Pending {
		m.deliverLocked(id, e)
	}
}

// resume gives r, about to run, what the last runtime of its workspace knew
// and the events kept for it. The caller holds reloadMu.
func (m *Manager) resume(r *Running) {
	id := r.Entry.Workspace.ID
	c, ok := m.carry[id]
	delete(m.carry, id)
	sb := m.standby[id]
	open := sb != nil && sb.open()
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.held[id]
	delete(m.held, id)
	if ok && c.settings == r.settings {
		r.Runtime.Resume(c.carry, h != nil && !h.lossy && open)
	}
	if h != nil {
		for _, e := range h.events {
			r.Runtime.Deliver(e)
		}
	}
}
