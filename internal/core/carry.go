package core

import (
	"maps"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// catchUpFor bounds the checks that read only what is new after Resume, in
// case capture's live connection does not open.
const catchUpFor = 5 * time.Minute

// Carry is what a stopped runtime knew, for the next runtime of the same
// workspace with the same settings: a delete stops capture for seconds, and
// without it the next runtime started from nothing, read every saved thread
// again, and held back the events of the stop until it had (#148).
type Carry struct {
	// Ready is false when the runtime never read its channels; nothing
	// else is set then.
	Ready      bool
	marked     map[pluginapi.Key]bool
	active     map[string]bool
	watermarks map[string]time.Time
	lastFull   time.Time
	failures   map[pluginapi.Key]string
	gaps       map[pluginapi.Key][]pluginapi.Gap
	names      map[string]string
	lastNames  time.Time
	// Pending are the events received and not handled yet, those whose
	// handling the stop cut short among them.
	Pending []pluginapi.Event
	// Lost is set when events may have been dropped (the queue overflowed,
	// or the runtime stopped while its session was down): what they were
	// about is known only to a check of everything.
	Lost bool
}

// Carry returns what r knew and the events it had not handled. Call it only
// once Run has returned; r's queue is emptied.
func (r *Runtime) Carry() *Carry {
	// The events being handled when the runtime stopped come first: they
	// were received before those still queued.
	c := &Carry{Pending: r.inflight, Lost: r.interrupted}
	r.inflight = nil
	for {
		e, ok := r.Queue.PopThread()
		if !ok {
			break
		}
		c.Pending = append(c.Pending, e)
	}
	if dropped, generation := r.Queue.Repairs(); generation > 0 {
		c.Lost = true
		c.Pending = append(c.Pending, dropped...)
	}
	if !r.channelsRead {
		return c
	}
	c.Ready = true
	c.marked, c.active, c.watermarks = maps.Clone(r.marked), maps.Clone(r.active), maps.Clone(r.watermarks)
	c.failures, c.gaps, c.lastFull = maps.Clone(r.failures), maps.Clone(r.gaps), r.lastFull
	r.mu.RLock()
	c.names, c.lastNames = maps.Clone(r.names), r.lastNames
	r.mu.RUnlock()
	return c
}

// Resume gives a runtime that has not run yet what the previous one knew.
// complete says no event was missed between the two (the host kept every
// event received meanwhile and hands them over with Deliver): the first
// check then reads only what is new. Otherwise it is a check of
// everything, as after any start. Call it before Run.
func (r *Runtime) Resume(c *Carry, complete bool) {
	if c == nil || !c.Ready {
		return
	}
	r.marked, r.active, r.watermarks = maps.Clone(c.marked), maps.Clone(c.active), maps.Clone(c.watermarks)
	r.failures, r.gaps = maps.Clone(c.failures), maps.Clone(c.gaps)
	r.channelsRead = true
	r.polled.Store(int64(len(r.active)))
	complete = complete && !c.Lost
	if complete {
		r.lastFull = c.lastFull
	}
	r.catchUp = complete
	r.catchUpUntil = r.now().Add(catchUpFor)
	r.mu.Lock()
	r.names, r.lastNames = maps.Clone(c.names), c.lastNames
	r.mu.Unlock()
}
