package slack

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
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
			if !errors.Is(err, errRateLimited) {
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
			if r.p == prioBackground && !errors.Is(r.err, errRateLimited) {
				t.Fatal("background took the user's slot", r.err)
			}
		}
		g.Observe("users.list", time.Second)
		paused, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := g.Wait(paused, "users.list", prioUser); !errors.Is(err, errRateLimited) {
			t.Fatal("ignored retry-after", err)
		}
		if err := g.Wait(context.Background(), "emoji.list", prioUser); err != nil {
			t.Fatal("other method paused", err)
		}

	})
}

// A 429 pauses the queue; a second one within ten minutes also reduces
// future throughput. One alone does not: it is answered by its Retry-After.
func TestBudgetLearnsLowerAllowance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		g.Observe("users.list", 0)
		if g.methods["users.list"].limit != 0 {
			t.Fatal("a single 429 lowered the allowance")
		}
		g.Observe("users.list", 0)
		for range 5 {
			if err := g.Wait(context.Background(), "users.list", prioUser); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := g.Wait(ctx, "users.list", prioUser); !errors.Is(err, errRateLimited) {
			t.Fatal("429 did not lower budget", err)
		}

	})
}

// Starting a workspace and each action a person takes begin with several
// identity checks in a row. They must not wait for each other: a second
// between each made a start take seconds, in which a newly marked thread
// was read as marked before the workflow existed and never deleted.
func TestBudgetIdentityChecksAreNotSpaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		start := time.Now()
		for range 50 {
			if err := g.Wait(context.Background(), "auth.test", prioCapture); err != nil {
				t.Fatal(err)
			}
		}
		if waited := time.Since(start); waited != 0 {
			t.Fatal("identity checks waited for each other:", waited)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := g.Wait(ctx, "auth.test", prioCapture); !errors.Is(err, errRateLimited) {
			t.Fatal("exceeded 50/min", err)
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
		if err := g.Wait(ctx, "conversations.replies", prioCapture); !errors.Is(err, errRateLimited) {
			t.Fatal("exceeded 25/min", err)
		}

	})
}

// The routine check never uses its share of a minute at once: eight reads go
// together, the rest one every five seconds, so no read waits long. A whole
// allowance at once made the next read wait up to a minute inside a capture
// step that may take 30 seconds; capture was then restarted and never
// reached later threads, and a deletion that was due waited behind it.
func TestBudgetPacesRoutineReads(t *testing.T) {
	const share, together, pace = 20, 8, 5 * time.Second
	routine := pluginapi.WithRoutine(context.Background(), true)
	for _, method := range []string{"reactions.get", "conversations.replies", "conversations.history", "chat.getPermalink"} {
		t.Run(method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newBudgetGate(realBudgetClock{})
				sent := []time.Time{}
				for range 3 * share {
					before := time.Now()
					if err := g.Wait(routine, method, priorityOf(routine)); err != nil {
						t.Fatal(err)
					}
					if waited := time.Since(before); waited > pace {
						t.Fatalf("read %d waited %v, more than %v", len(sent), waited, pace)
					}
					sent = append(sent, time.Now())
				}
				if sent[together-1] != sent[0] || sent[together] == sent[0] {
					t.Fatal("the first eight reads after a quiet time go together, and no more")
				}
				for i, at := range sent {
					n := 0
					for _, other := range sent[i:] {
						if other.Sub(at) < time.Minute {
							n++
						}
					}
					if n > share {
						t.Fatalf("%d routine sends in a minute, share %d", n, share)
					}
				}
				// What is about one thread is not paced and finds the
				// reserve free: five reads at once.
				before := time.Now()
				for range 5 {
					if err := g.Wait(context.Background(), method, prioCapture); err != nil {
						t.Fatal(err)
					}
				}
				if time.Since(before) != 0 {
					t.Fatal("a thread's read waited behind the routine check:", time.Since(before))
				}
				// Quiet time earns the reads that go together back.
				time.Sleep(time.Minute)
				before = time.Now()
				for range together {
					if err := g.Wait(routine, method, priorityOf(routine)); err != nil {
						t.Fatal(err)
					}
				}
				if time.Since(before) != 0 {
					t.Fatal("after a quiet minute:", time.Since(before))
				}
			})
		})
	}
}

// The routine check leaves a fifth of the allowance for the work somebody
// waits for. A check at a start and the one that follows a new connection
// used all 25 reads; the read of a reaction made just then was refused and
// the thread was not saved for a minute.
func TestBudgetRoutineCheckLeavesAReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		routine := pluginapi.WithRoutine(context.Background(), true)
		asked := pluginapi.WithRoutine(routine, false)
		if priorityOf(routine) != prioBackground || priorityOf(asked) != prioCapture || priorityOf(withPriority(routine, prioUser)) != prioUser {
			t.Fatal("only the routine check is background work")
		}
		// The first check of a session: 17 reads at once.
		start := time.Now()
		for range 17 {
			if err := g.Wait(context.Background(), "reactions.get", prioCapture); err != nil {
				t.Fatal(err)
			}
		}
		// The routine check that follows takes three more and no further.
		for range 3 {
			if err := g.Wait(routine, "reactions.get", prioBackground); err != nil {
				t.Fatal(err)
			}
		}
		step, cancel := context.WithTimeout(routine, 30*time.Second)
		defer cancel()
		if err := g.Wait(step, "reactions.get", prioBackground); !errors.Is(err, errRateLimited) {
			t.Fatal("the routine check took the reserve:", err)
		}
		// A new reaction, and a thread asked for inside the check.
		for _, ctx := range []context.Context{context.Background(), asked} {
			for range 2 {
				if err := g.Wait(ctx, "reactions.get", priorityOf(ctx)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if time.Since(start) != 0 {
			t.Fatal("a thread's read waited:", time.Since(start))
		}
		// Lists and identities are not what a check uses up: no reserve.
		for range 25 {
			if err := g.Wait(routine, "users.conversations", prioBackground); err != nil {
				t.Fatal(err)
			}
		}
		if time.Since(start) != 0 {
			t.Fatal("a list waited:", time.Since(start))
		}
	})
}

// The check that is waited for (the first after a start, the one after a
// change to the workflow) keeps no pace but leaves the same fifth: it took
// all 25 reads, and a thread marked in the minute after ChatKeeper started
// was refused and not saved until the next minute.
func TestBudgetWaitedForCheckLeavesAReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		first := pluginapi.WithSweep(pluginapi.WithRoutine(context.Background(), false), true)
		asked := pluginapi.WithSweep(first, false)
		if priorityOf(first) != prioCapture || !pluginapi.Sweep(first) || pluginapi.Sweep(asked) || pluginapi.Sweep(context.Background()) {
			t.Fatal("the first check is a check of every channel, and not background work")
		}
		if !pluginapi.Sweep(pluginapi.WithRoutine(context.Background(), true)) {
			t.Fatal("the routine check is a check of every channel")
		}
		start := time.Now()
		for _, method := range []string{"conversations.replies", "reactions.get"} {
			// Its share goes at once: nothing is paced.
			for range 20 {
				if err := g.Wait(first, method, priorityOf(first)); err != nil {
					t.Fatal(err)
				}
			}
			if time.Since(start) != 0 {
				t.Fatal("the check that is waited for was paced:", time.Since(start))
			}
			step, cancel := context.WithTimeout(first, 30*time.Second)
			if err := g.Wait(step, method, priorityOf(step)); !errors.Is(err, errRateLimited) {
				t.Fatal("the check took the reserve:", err)
			}
			cancel()
			// A new reaction, read inside the check and after it.
			for _, ctx := range []context.Context{asked, context.Background()} {
				for range 2 {
					if err := g.Wait(ctx, method, priorityOf(ctx)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if time.Since(start) != 0 {
				t.Fatal("a thread's read waited:", time.Since(start))
			}
		}
		// Forty seconds on, the share comes back in twenty: a wait a step
		// could afford. The routine check is refused all the same, at once.
		// Capture does one thing at a time; a routine read that waited here
		// held up the due deletion the reserve is for, which gave up
		// ("Could not delete").
		time.Sleep(40 * time.Second)
		routine := pluginapi.WithRoutine(context.Background(), true)
		step, cancel := context.WithTimeout(routine, 30*time.Second)
		if err := g.Wait(step, "reactions.get", priorityOf(step)); !errors.Is(err, errRateLimited) {
			t.Fatal("the routine check waited for its share:", err)
		}
		cancel()
		if err := g.Wait(asked, "reactions.get", priorityOf(asked)); err != nil || time.Since(start) != 40*time.Second {
			t.Fatal("the due deletion's read waited or was refused:", err, time.Since(start))
		}
		// Four seconds before the share is back, no longer than its pace,
		// the routine check waits for it.
		time.Sleep(16 * time.Second)
		if err := g.Wait(routine, "reactions.get", priorityOf(routine)); err != nil || time.Since(start) != time.Minute {
			t.Fatal("the routine check did not wait the four seconds:", err, time.Since(start))
		}
		// The check that is waited for takes the rest of the new minute's
		// share (less that read and the one of twenty seconds ago), and
		// waits for more as long as its step can afford.
		for range 18 {
			if err := g.Wait(first, "reactions.get", priorityOf(first)); err != nil {
				t.Fatal(err)
			}
		}
		if time.Since(start) != time.Minute {
			t.Fatal("the next minute's share waited:", time.Since(start)-time.Minute)
		}
		// Forty seconds: more than three quarters of a 50-second step would
		// leave too little for the call itself, so that is refused too.
		step, cancel = context.WithTimeout(first, 50*time.Second)
		if err := g.Wait(step, "reactions.get", priorityOf(step)); !errors.Is(err, errRateLimited) || time.Since(start) != time.Minute {
			t.Fatal("a wait to the end of the step was not refused:", err, time.Since(start))
		}
		cancel()
		step, cancel = context.WithTimeout(first, time.Minute)
		defer cancel()
		if err := g.Wait(step, "reactions.get", priorityOf(step)); err != nil || time.Since(start) != 100*time.Second {
			t.Fatal("the check that is waited for did not wait for its share:", err, time.Since(start))
		}
	})
}

// The setup screens and a workspace's start read lists and identities a few
// times in a row; those are not the routine check's reads and keep no pace.
func TestBudgetDoesNotPaceListsAndIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		start := time.Now()
		for method, n := range map[string]int{"users.conversations": 25, "conversations.list": 10, "users.info": 50, "bots.info": 25, "chat.delete": 25} {
			for i := range n {
				if err := g.Wait(context.Background(), method, []priority{prioBackground, prioCapture}[i%2]); err != nil {
					t.Fatal(method, err)
				}
			}
		}
		if waited := time.Since(start); waited != 0 {
			t.Fatal("waited:", waited)
		}
	})
}

// A wait that cannot end before the caller's own limit is refused at once,
// like an active Retry-After: the capture step ends and the next continues.
// Waiting it out ran the step out of time, which restarts capture.
func TestBudgetRefusesAWaitTheCallerCannotAfford(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		for range 25 {
			if err := g.Wait(context.Background(), "reactions.get", prioUser); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		step, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := g.Wait(step, "reactions.get", prioCapture); !errors.Is(err, errRateLimited) {
			t.Fatal("a minute's wait inside a 30 second step:", err)
		}
		if time.Since(start) != 0 {
			t.Fatal("the refusal was not immediate:", time.Since(start))
		}
		// A wait that fits is waited out.
		long, cancelLong := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancelLong()
		if err := g.Wait(long, "reactions.get", prioCapture); err != nil || time.Since(start) != time.Minute {
			t.Fatal("a wait that fits:", err, time.Since(start))
		}
	})
}

// An allowance lowered by a 429 comes back after quiet time; kept for ever,
// a few slow-downs over weeks left capture at one call a minute.
func TestBudgetRelearnsAllowance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		for range 3 {
			g.Observe("reactions.get", 0)
		}
		if got := g.methods["reactions.get"].limit; got != 6 {
			t.Fatal("three 429s in a row:", got)
		}
		for _, want := range []int{6, 12, 24, 0} {
			if err := g.Wait(context.Background(), "reactions.get", prioUser); err != nil {
				t.Fatal(err)
			}
			if got := g.methods["reactions.get"].limit; got != want {
				t.Fatalf("limit %d, want %d", got, want)
			}
			time.Sleep(relearnAfter * time.Minute)
		}
	})
}

func TestBudgetSpacesFortyHistoryCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newBudgetGate(realBudgetClock{})
		g.window = time.Minute
		// The routine check of 40 channels.
		routine := pluginapi.WithRoutine(context.Background(), true)
		sent := make([]time.Time, 0, 40)
		for range 40 {
			if err := g.Wait(routine, "conversations.history", priorityOf(routine)); err != nil {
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
			if n > 20 {
				t.Fatalf("%d history sends in a budget window", n)
			}
		}
		// Eight go together, then one every five seconds.
		if sent[39].Sub(sent[0]) != 32*5*time.Second {
			t.Fatal("history sweep was not spaced:", sent[39].Sub(sent[0]))
		}
		// The check that follows a change to the workflow is not routine and
		// does not wait: a thread marked before it ends counts as marked
		// before the change.
		asked := newBudgetGate(realBudgetClock{})
		first := context.Background()
		start := time.Now()
		for range 25 {
			if err := asked.Wait(first, "conversations.history", priorityOf(first)); err != nil {
				t.Fatal(err)
			}
		}
		if time.Since(start) != 0 {
			t.Fatal("the check that was waited for waited:", time.Since(start))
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
		if err := g.Wait(ctx, "users.list", prioUser); !errors.Is(err, errRateLimited) {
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
		if err := g.Wait(ctx, "users.list", prioUser); !errors.Is(err, errRateLimited) {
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
			routine := pluginapi.WithRoutine(context.Background(), true)
			if err := g.Wait(routine, "conversations.history", priorityOf(routine)); err != nil {
				t.Fatal(err)
			}
		}
		if got := c.Now().Sub(time.Unix(1000, 0)); got != 32*5*time.Second {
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
					// The routine check keeps a pace of its own
					// (TestBudgetPacesRoutineReads).
					if err := g.Wait(context.Background(), method, []priority{prioCapture, prioUser}[i%2]); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithDeadline(context.Background(), start.Add(time.Minute-time.Nanosecond))
				defer cancel()
				if err := g.Wait(ctx, method, prioUser); !errors.Is(err, errRateLimited) {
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
