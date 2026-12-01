package slack

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type budgetRequest struct {
	p      priority
	flight *flightPriority
	// routine: the call belongs to the check of every channel the host
	// started on its timer (pluginapi.WithRoutine).
	routine bool
	// sweep: the call belongs to a check of every channel, routine or
	// waited for (pluginapi.WithSweep).
	sweep bool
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
	// learned is when limit was last lowered by a 429, or raised again;
	// struck is when the last 429 was seen.
	learned, struck time.Time
	// spare is how many routine reads may be sent now, and earned when the
	// last of them was earned (see paced).
	spare  int
	earned time.Time
	queue  []*budgetRequest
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

// relearnAfter is how many quiet windows pass before an allowance lowered by
// a 429 is raised again.
const relearnAfter = 10

func newBudgetGate(clock BudgetClock) *budgetGate {
	return &budgetGate{methods: map[string]*methodBudget{}, changed: make(chan struct{}), window: time.Minute, clock: clock}
}

func methodAllowance(method string) int {
	switch method {
	case "users.list", "conversations.list", "emoji.list", "reactions.remove":
		return 10
	case "users.info", "files.info":
		return 50
	case "auth.test":
		// Special tier, published as "hundreds of requests per minute". Every
		// start of a workspace and every action a person takes begins with
		// it, several in a row, so it has a per-minute allowance like the
		// tiers and is never spaced a second apart: that made a start take
		// seconds, during which nothing was captured or deleted.
		return 50
	case "chat.postMessage", "file.download":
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
	r.routine = pluginapi.Routine(ctx)
	r.sweep = pluginapi.Sweep(ctx)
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
		full := methodAllowance(method)
		// A lower allowance learned from a 429 is not kept for ever: after
		// ten quiet minutes it is doubled, up to the usual one.
		if m.limit > 0 && !m.learned.IsZero() && !now.Before(m.learned.Add(relearnAfter*g.window)) {
			m.limit, m.learned = m.limit*2, now
			if m.limit >= full {
				m.limit = 0
			}
		}
		allowance := full
		if m.limit > 0 {
			allowance = m.limit
		}
		// Special methods have no published per-workspace minimum: use 1/s.
		if specialMethod(method) && len(m.sent) > 0 {
			next = maxTime(next, m.sent[len(m.sent)-1].Add(time.Second))
		} else if len(m.sent) >= allowance {
			next = maxTime(next, m.sent[0].Add(g.window))
		}
		// A check of every channel reads every marked thread again, so it
		// is what uses an allowance up. It keeps a fifth of it back for the
		// work about one thread that somebody waits for (a new reaction, a
		// deletion that is due). That holds for the check that is waited
		// for too (the first of a session, the one after a change to the
		// workflow): it took all of the allowance, and a thread marked in
		// the minute after ChatKeeper started was not saved until the next.
		//
		// The routine check, which nobody waits for, waits for its share no
		// longer than its own pace (5 seconds for 25 a minute); a longer
		// wait is refused at once, as an active Retry-After is, and the
		// check reads the thread again later. Capture does one thing at a
		// time, so a routine read that waited here (20 seconds, when the
		// step could afford them) held up the work the reserve is for: a
		// deletion that was due gave up and showed "Could not delete".
		if r.sweep && paced(method) {
			share := routineShare(allowance)
			if n := len(m.sent); n >= share {
				free := m.sent[n-share].Add(g.window)
				if r.routine && free.Sub(now) > g.window/time.Duration(max(1, share-max(1, share*2/5))) {
					return errRateLimited
				}
				next = maxTime(next, free)
			}
		}
		// The routine check is also spread over the minute: a few reads go
		// together, then one at a time at an even pace. A whole minute's
		// allowance at once made the next read wait up to a minute: longer
		// than a capture step may take, so capture was restarted instead of
		// continuing, and a deletion that was due waited behind it.
		routine := r.routine && paced(method)
		if routine {
			share := routineShare(allowance)
			together := max(1, share*2/5)
			pace := g.window / time.Duration(max(1, share-together))
			if m.earned.IsZero() {
				m.spare, m.earned = together, now
			}
			// Each pace of time earns one more read, up to those that may
			// go together.
			if n := int(now.Sub(m.earned) / pace); n > 0 {
				m.spare, m.earned = m.spare+n, m.earned.Add(time.Duration(n)*pace)
			}
			if m.spare >= together {
				m.spare, m.earned = together, now
			}
			if m.spare == 0 {
				next = maxTime(next, m.earned.Add(pace))
			}
		}
		if first == r && !next.After(now) {
			if routine {
				m.spare--
			}
			m.sent = append(m.sent, now)
			return nil
		}
		delay := next.Sub(now)
		// A wait the caller cannot afford is refused now, as an active
		// Retry-After is (waitCooldown): the capture step ends and the next
		// one continues, instead of the step running out of time.
		// (An injected clock does not pass real time while it waits.)
		// So is a wait that would leave less than a quarter of the caller's
		// time for the call itself: a read let through at the very end of
		// a 30-second capture step ran into the step's limit, capture was
		// restarted, and a deletion due just then found it not running.
		if _, real := g.clock.(realBudgetClock); real {
			if deadline, ok := ctx.Deadline(); ok && delay > 0 && time.Until(deadline)*3/4 < delay {
				return errRateLimited
			}
		}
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
	// One 429 is answered by waiting as long as it asks. A second one within
	// ten minutes says the pace itself is too high: the allowance is halved.
	// (Halving on the first left capture at half speed after any single
	// slow-down: with a dozen marked threads a check then no longer fits in
	// its minute.)
	now := g.clock.Now()
	again := !m.struck.IsZero() && now.Before(m.struck.Add(relearnAfter*g.window))
	m.struck = now
	if again && !specialMethod(method) {
		limit := m.limit
		if limit == 0 {
			limit = methodAllowance(method)
		}
		m.limit, m.learned = max(1, limit/2), now
	}
	g.signal()
}

// paced names the reads capture makes for every thread on every check of
// all channels, the calls that use an allowance up. Every such check
// (pluginapi.WithSweep) leaves a fifth of the allowance alone (5 of 25).
// The routine one (pluginapi.WithRoutine) also keeps a pace: two fifths of
// its share may go together (8 of 20), the rest one at a time (every 5
// seconds); the check that is waited for (the first of a session, the one
// after a change to the workflow) sends its share as it comes. The work
// about one thread that somebody waits for (a new reaction, a deletion that
// is due) is sent as it comes, up to the allowance.
func paced(method string) bool {
	switch method {
	case "conversations.history", "conversations.replies", "reactions.get", "chat.getPermalink":
		return true
	}
	return false
}

// routineShare is how much of a method's allowance the routine check may
// use in a minute: all but a fifth.
func routineShare(allowance int) int { return allowance - allowance/5 }

// specialMethod names the calls sent at most once a second: posting has a
// published limit of about one message a second, and file downloads none.
func specialMethod(method string) bool {
	return method == "chat.postMessage" || method == "file.download"
}
