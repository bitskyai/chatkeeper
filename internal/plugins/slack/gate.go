package slack

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// priority orders calls waiting for the same budget: a person waiting comes
// before capture, capture before background refreshes.
type priority int

const (
	prioBackground priority = iota
	prioCapture
	prioUser
)

// callGate decides when a call may be sent. There is one per workspace token.
type callGate interface {
	// Wait blocks until this call may be sent.
	Wait(ctx context.Context, method string, p priority) error
	// Observe is told that a 429 was seen for method.
	Observe(method string, retryAfter time.Duration)
}

// openGate lets everything through.
type openGate struct{}

func (openGate) Wait(context.Context, string, priority) error { return nil }
func (openGate) Observe(string, time.Duration)                {}

type priorityKey struct{}
type flightPriorityKey struct{}

// flightPriority carries promotions to queued calls and later pages of a refresh.
type flightPriority struct {
	value atomic.Int32
	mu    sync.Mutex
	gates map[*budgetGate]int
}

func (p *flightPriority) promote(next priority) {
	for {
		old := p.value.Load()
		if int32(next) <= old {
			return
		}
		if p.value.CompareAndSwap(old, int32(next)) {
			break
		}
	}
	p.mu.Lock()
	gates := make([]*budgetGate, 0, len(p.gates))
	for g := range p.gates {
		gates = append(gates, g)
	}
	p.mu.Unlock()
	for _, g := range gates {
		g.mu.Lock()
		g.signal()
		g.mu.Unlock()
	}
}

// withPriority marks every call made with the returned context.
func withPriority(ctx context.Context, p priority) context.Context {
	return context.WithValue(ctx, priorityKey{}, p)
}

// priorityOf is the priority a context carries; an unmarked call is capture,
// and the host's routine work is background.
func priorityOf(ctx context.Context) priority {
	if p, ok := ctx.Value(flightPriorityKey{}).(*flightPriority); ok {
		return priority(p.value.Load())
	}
	if p, ok := ctx.Value(priorityKey{}).(priority); ok {
		return p
	}
	// The host's periodic check of every channel: nobody waits for it.
	if pluginapi.Routine(ctx) {
		return prioBackground
	}
	return prioCapture
}

// gateMethod names a request for the gate: the API method, or
// "file.download" for a file.
func gateMethod(req *http.Request, file bool) string {
	if file {
		return "file.download"
	}
	return pathLast(req.URL.Path)
}
