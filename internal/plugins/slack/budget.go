package slack

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

type budgetRequest struct {
	p      priority
	flight *flightPriority
}

func (r *budgetRequest) priority() priority {
	if r.flight != nil {
		return priority(r.flight.value.Load())
	}
	return r.p
}

type methodBudget struct {
	sent  []time.Time
	until time.Time
	limit int
	queue []*budgetRequest
}
type budgetGate struct {
	mu      sync.Mutex
	methods map[string]*methodBudget
	changed chan struct{}
	window  time.Duration
	clock   BudgetClock
}

func newGate() callGate {
	clock := BudgetClock(realBudgetClock{})
	if option := budgetClock.Load(); option != nil {
		clock = option.clock
	}
	return newBudgetGate(clock)
}

// BudgetClock controls budget time and waiting independently of snapshot freshness.
// Wait returns when until is reached, ctx is cancelled, or changed is closed.
type BudgetClock interface {
	Now() time.Time
	Wait(ctx context.Context, until time.Time, changed <-chan struct{})
}
type clockOption struct{ clock BudgetClock }

var budgetClock atomic.Pointer[clockOption]

// SetBudgetClock installs a clock for newly constructed workspace gates. Call
// only while callers are quiescent; restore after all refreshes have settled.
// Nil selects the real clock. No token or transport gets special treatment.
func SetBudgetClock(clock BudgetClock) func() {
	var option *clockOption
	if clock != nil {
		option = &clockOption{clock: clock}
	}
	old := budgetClock.Swap(option)
	gates.Clear()
	return func() { budgetClock.Store(old); gates.Clear() }
}

type realBudgetClock struct{}

func (realBudgetClock) Now() time.Time { return time.Now() }
func (realBudgetClock) Wait(ctx context.Context, until time.Time, changed <-chan struct{}) {
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-changed:
	case <-timer.C:
	}
}
func newBudgetGate(clock BudgetClock) *budgetGate {
	return &budgetGate{methods: map[string]*methodBudget{}, changed: make(chan struct{}), window: time.Minute, clock: clock}
}

func methodAllowance(method string) int {
	switch method {
	case "users.list", "conversations.list", "emoji.list", "reactions.remove":
		return 10
	case "users.info", "files.info":
		return 50
	case "auth.test", "chat.postMessage", "file.download":
		return 1
	default:
		return 25
	}
}

func (g *budgetGate) method(method string) *methodBudget {
	m := g.methods[method]
	if m == nil {
		m = &methodBudget{}
		g.methods[method] = m
	}
	return m
}
func (g *budgetGate) signal() { close(g.changed); g.changed = make(chan struct{}) }

func (g *budgetGate) Wait(ctx context.Context, method string, p priority) error {
	g.mu.Lock()
	m := g.method(method)
	r := &budgetRequest{p: p}
	if fp, ok := ctx.Value(flightPriorityKey{}).(*flightPriority); ok {
		r.flight = fp
		fp.mu.Lock()
		fp.gates[g]++
		fp.mu.Unlock()
		defer func() {
			fp.mu.Lock()
			fp.gates[g]--
			if fp.gates[g] == 0 {
				delete(fp.gates, g)
			}
			fp.mu.Unlock()
		}()
	}
	m.queue = append(m.queue, r)
	defer func() {
		for i, q := range m.queue {
			if q == r {
				m.queue = append(m.queue[:i], m.queue[i+1:]...)
				break
			}
		}
		g.signal()
		g.mu.Unlock()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := g.clock.Now()
		for len(m.sent) > 0 && !m.sent[0].Add(g.window).After(now) {
			m.sent = m.sent[1:]
		}
		first := m.queue[0]
		for _, q := range m.queue {
			if q.priority() > first.priority() {
				first = q
			}
		}
		next := m.until
		allowance := methodAllowance(method)
		if m.limit > 0 {
			allowance = m.limit
		}
		// Special methods have no published per-workspace minimum: use 1/s.
		if specialMethod(method) && len(m.sent) > 0 {
			next = maxTime(next, m.sent[len(m.sent)-1].Add(time.Second))
		} else if len(m.sent) >= allowance {
			next = maxTime(next, m.sent[0].Add(g.window))
		}
		if method == "conversations.history" && len(m.sent) > 0 {
			next = maxTime(next, m.sent[len(m.sent)-1].Add(g.window/time.Duration(allowance)))
		}
		if first == r && !next.After(now) {
			m.sent = append(m.sent, now)
			return nil
		}
		delay := next.Sub(now)
		if delay <= 0 {
			delay = g.window
		}
		changed := g.changed
		g.mu.Unlock()
		g.clock.Wait(ctx, now.Add(delay), changed)
		g.mu.Lock()
	}
}
func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (g *budgetGate) Observe(method string, retryAfter time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	m := g.method(method)
	m.until = maxTime(m.until, g.clock.Now().Add(retryAfter))
	if !specialMethod(method) {
		limit := m.limit
		if limit == 0 {
			limit = methodAllowance(method)
		}
		m.limit = max(1, limit/2)
	}
	g.signal()
}

func specialMethod(method string) bool {
	return method == "auth.test" || method == "chat.postMessage" || method == "file.download"
}
