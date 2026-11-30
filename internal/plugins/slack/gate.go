package slack

import (
	"context"
	"net/http"
	"time"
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

// withPriority marks every call made with the returned context.
func withPriority(ctx context.Context, p priority) context.Context {
	return context.WithValue(ctx, priorityKey{}, p)
}

// priorityOf is the priority a context carries; an unmarked call is capture.
func priorityOf(ctx context.Context) priority {
	if p, ok := ctx.Value(priorityKey{}).(priority); ok {
		return p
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
