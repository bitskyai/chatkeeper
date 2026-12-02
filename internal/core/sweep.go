package core

import (
	"context"
	"slices"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// handle captures the thread an event from the queue is about. The event is
// acknowledged only once handled: until then it stays in r.inflight, and if
// the runtime stops meanwhile (a delete suspends capture) it stays there for
// Carry to hand to the next runtime, which handles it again instead of
// losing it (#148). A capture is idempotent, so a handling cut short after
// its save only saves nothing new the second time.
func (r *Runtime) handle(ctx context.Context, s pluginapi.Session, event pluginapi.Event) (bool, error) {
	key := pluginapi.Key{Channel: event.Channel, RootTS: event.RootTS}
	if !r.active[key.Channel] || event.Kind != "reaction" && !r.marked[key] {
		return false, nil
	}
	r.inflight = append(r.inflight, event)
	changed, e := r.refresh(ctx, s, key, event.ItemTS)
	if ctx.Err() == nil {
		if i := slices.Index(r.inflight, event); i >= 0 {
			r.inflight = slices.Delete(r.inflight, i, i+1)
		}
	}
	return changed, e
}

// noteCaptured records that k was just captured by work other than the
// check of all channels that may be reading it. A capture that failed (e)
// saved nothing and read nothing newer that counts, so it does not overtake
// the check: dropping the check's read then would leave the thread unsaved
// while the check reports it done.
func (r *Runtime) noteCaptured(k pluginapi.Key, e error) {
	if e == nil && r.sweeping[k] > 0 {
		r.captures++
		r.captured[k] = r.captures
	}
}

// sweepRefresh is a check of all channels capturing k, item as in refresh.
// Its reads, which take long when the platform asks to wait, are made off
// the capture goroutine, which meanwhile handles new events and requested
// captures (callServing): a slow check does not hold back a new reaction
// (#148). Those may capture k itself meanwhile; their capture read k later,
// so what this one read is dropped rather than saved over theirs: one thread
// is captured by one piece of work at a time, in the order of their reads.
func (r *Runtime) sweepRefresh(ctx context.Context, s pluginapi.Session, k pluginapi.Key, item string, serveChecks bool) (bool, error) {
	r.sweeping[k]++
	start := r.captures
	read, e := callServing(ctx, r, s, serveChecks, func(c context.Context) (captureRead, error) {
		return r.readCapture(c, s, k, item, false)
	})
	overtaken := r.captured[k] > start
	if r.sweeping[k]--; r.sweeping[k] == 0 {
		delete(r.sweeping, k)
		delete(r.captured, k)
	}
	if overtaken && !fatal(e) {
		// A later capture read and handled k (noteCaptured): what this
		// check read is older. Only a capture that succeeded overtakes.
		return false, nil
	}
	changed := false
	if e == nil {
		changed, e = r.applyCapture(ctx, k, read)
	}
	// A nested check reading k too sees this capture.
	r.noteCaptured(k, e)
	r.noteResult(ctx, k, changed, e)
	return changed, e
}
