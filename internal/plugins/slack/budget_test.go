package slack

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestBudgetBurstAndMethodIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		for _, method := range []string{"users.list", "conversations.list", "emoji.list"} {
			for range 10 {
				if err := g.Wait(context.Background(), method, prioBackground); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			err := g.Wait(ctx, method, prioUser)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s exceeded ten calls: %v", method, err)
			}
		}

	})
}

func TestBudgetPriorityCancellationAndRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		g.window = 200 * time.Millisecond
		g.methods["users.list"] = &methodBudget{limit: 1, sent: []time.Time{time.Now()}}
		type result struct {
			p   priority
			err error
		}
		results := make(chan result, 2)
		ctx, cancelQueue := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancelQueue()
		var wg sync.WaitGroup
		for _, p := range []priority{prioBackground, prioUser} {
			wg.Add(1)
			go func() { defer wg.Done(); results <- result{p, g.Wait(ctx, "users.list", p)} }()
		}
		wg.Wait()
		for range 2 {
			r := <-results
			if r.p == prioUser && r.err != nil {
				t.Fatal("user was not admitted first", r.err)
			}
			if r.p == prioBackground && !errors.Is(r.err, context.DeadlineExceeded) {
				t.Fatal("background took the user's slot", r.err)
			}
		}
		g.Observe("users.list", time.Second)
		paused, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := g.Wait(paused, "users.list", prioUser); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("ignored retry-after", err)
		}
		if err := g.Wait(context.Background(), "emoji.list", prioUser); err != nil {
			t.Fatal("other method paused", err)
		}

	})
}

// A 429 reduces future throughput as well as pausing the current queue.
func TestBudgetLearnsLowerAllowance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		g.Observe("users.list", 0)
		for range 5 {
			if err := g.Wait(context.Background(), "users.list", prioUser); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := g.Wait(ctx, "users.list", prioUser); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("429 did not lower budget", err)
		}

	})
}

func TestBudgetTierThreeBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		for range 25 {
			if err := g.Wait(context.Background(), "conversations.replies", prioCapture); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := g.Wait(ctx, "conversations.replies", prioCapture); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("exceeded 25/min", err)
		}

	})
}

func TestBudgetSpacesFortyHistoryCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		g.window = time.Minute
		sent := make([]time.Time, 0, 40)
		for range 40 {
			if err := g.Wait(context.Background(), "conversations.history", prioCapture); err != nil {
				t.Fatal(err)
			}
			sent = append(sent, time.Now())
		}
		for i := range sent {
			n := 0
			for _, when := range sent[i:] {
				if when.Sub(sent[i]) < time.Minute {
					n++
				}
			}
			if n > 25 {
				t.Fatalf("%d history sends in a budget window", n)
			}
		}
		if sent[39].Sub(sent[0]) < 39*time.Minute/25 {
			t.Fatal("history burst was not spaced")
		}

	})
}

func TestBudgetRollingWindowKeepsRecentCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		// Nine recent calls and one older than a minute leave exactly one slot.
		now := time.Now()
		m := &methodBudget{sent: []time.Time{now.Add(-61 * time.Second)}}
		for range 9 {
			m.sent = append(m.sent, now.Add(-30*time.Second))
		}
		g.methods["users.list"] = m
		if err := g.Wait(context.Background(), "users.list", prioUser); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := g.Wait(ctx, "users.list", prioUser); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("discarded recent calls across window boundary", err)
		}

	})
}

func TestBudgetRetryAfterNeverShortened(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		g.Observe("users.list", time.Second)
		g.Observe("users.list", 0)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := g.Wait(ctx, "users.list", prioUser); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("shortened active pause", err)
		}

	})
}

func TestBudgetCancelledRequestDoesNotConsumeSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := g.Wait(ctx, "users.list", prioUser); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		for range 10 {
			if err := g.Wait(context.Background(), "users.list", prioBackground); err != nil {
				t.Fatal(err)
			}
		}
		g.mu.Lock()
		queued := len(g.methods["users.list"].queue)
		g.mu.Unlock()
		if queued != 0 {
			t.Fatal("cancelled request remained in queue", queued)
		}

	})
}

// autoBudgetClock advances only budget time; snapshot TTLs remain independent.
type autoBudgetClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *autoBudgetClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *autoBudgetClock) Wait(ctx context.Context, until time.Time, changed <-chan struct{}) {
	c.mu.Lock()
	if until.After(c.now) {
		c.now = until
	}
	c.mu.Unlock()
}
func TestBudgetInjectableClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &autoBudgetClock{now: time.Unix(1000, 0)}
		g := newBudgetGate(c)
		for range 40 {
			if err := g.Wait(context.Background(), "conversations.history", prioCapture); err != nil {
				t.Fatal(err)
			}
		}
		if got := c.Now().Sub(time.Unix(1000, 0)); got != 39*time.Minute/25 {
			t.Fatalf("40 sends took %v", got)
		}

	})
}

func TestMain(m *testing.M) {
	restore := SetBudgetClock(&autoBudgetClock{now: time.Now()})
	code := m.Run()
	SettleFacts()
	restore()
	os.Exit(code)
}

func TestBudgetAllPublishedTiersWithMixedPriorities(t *testing.T) {
	for method, allowance := range map[string]int{
		"users.list": 10, "conversations.list": 10, "emoji.list": 10, "reactions.remove": 10,
		"conversations.history": 25, "conversations.replies": 25, "users.conversations": 25,
		"bots.info": 25, "team.billing.info": 25, "conversations.info": 25,
		"reactions.add": 25, "chat.delete": 25, "users.info": 50, "files.info": 50,
	} {
		t.Run(method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newBudgetGate(realBudgetClock{})
				start := time.Now()
				for i := range allowance {
					if err := g.Wait(context.Background(), method, priority(i%3)); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithDeadline(context.Background(), start.Add(time.Minute-time.Nanosecond))
				defer cancel()
				if err := g.Wait(ctx, method, prioUser); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("sent more than %d/min: %v", allowance, err)
				}
				if err := g.Wait(context.Background(), method, prioUser); err != nil {
					t.Fatal(err)
				}
				if time.Since(start) != time.Minute {
					t.Fatal("did not reopen at minute boundary", time.Since(start))
				}
			})
		})
	}
}
