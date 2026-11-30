//go:build !noslack && !windows

package web

import (
	"context"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Fixture requests still pass through the real budget; only its time advances.
// Snapshot TTLs and host time are controlled separately by existing fixtures.
type fixtureBudgetClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fixtureBudgetClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fixtureBudgetClock) Wait(ctx context.Context, until time.Time, changed <-chan struct{}) {
	c.mu.Lock()
	if until.After(c.now) {
		c.now = until
	}
	c.mu.Unlock()
}
func TestMain(m *testing.M) {
	restore := slack.SetBudgetClock(&fixtureBudgetClock{now: time.Now()})
	code := m.Run()
	slack.SettleFacts()
	restore()
	os.Exit(code)
}

// Restart acceptance uses PR 1's real refresher and PR 1b's on-disk store.
func TestPersistedSnapshotRealRefresherRestart(t *testing.T) {
	clock := newPageClock(t)
	fake := slacktest.New(t)
	db, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ws := pluginapi.Workspace{ID: "restart", Settings: pluginapi.Settings(`{"team_id":"TFIXTURE","app_id":"AFIXTURE"}`), Channels: []string{"CFIXTURE"}}
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-restart-synthetic", "cleanup_token": "xoxp-restart-synthetic"}, HTTP: fake.Client(), Facts: newFactStore(db)}
	p := slack.Plugin{}
	for _, kind := range pluginapi.FactKinds {
		if err := p.Refresh(context.Background(), ws, env, kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	slack.SettleFacts()
	methods := []string{"users.list", "conversations.list", "users.conversations", "emoji.list"}
	counts := func() []int {
		out := []int{}
		for _, method := range methods {
			out = append(out, fake.Calls(method))
		}
		return out
	}
	before := counts()
	env.Facts = newFactStore(db)
	p.Facts(context.Background(), ws, env)
	slack.SettleFacts()
	if got := counts(); !reflect.DeepEqual(got, before) {
		t.Fatalf("restart inside kept-for made list calls: %v → %v", before, got)
	}
	// Only channels expire after five minutes; people and emoji remain fresh.
	clock.Advance(5*time.Minute + time.Second)
	env.Facts = newFactStore(db)
	p.Facts(context.Background(), ws, env)
	slack.SettleFacts()
	want := append([]int(nil), before...)
	want[1]++
	want[2]++
	if got := counts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("expired channels: got %v want %v", got, want)
	}
	// At one hour each expired list is read exactly once, despite repeated views.
	clock.Advance(time.Hour)
	env.Facts = newFactStore(db)
	for range 10 {
		p.Facts(context.Background(), ws, env)
	}
	slack.SettleFacts()
	want[0]++
	want[1]++
	want[2]++
	want[3]++
	if got := counts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("expired lists: got %v want %v", got, want)
	}
}
