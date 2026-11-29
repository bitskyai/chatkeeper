package core

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// namesSession reports a channel name that tests can change, like a rename.
type namesSession struct {
	*fixtureSession
	mu    sync.Mutex
	names map[string]string
	asked [][]string
}

func (s *namesSession) InspectChannels(_ context.Context, ids []string) ([]pluginapi.ChannelStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, slices.Clone(ids))
	out := []pluginapi.ChannelStatus{}
	for _, id := range ids {
		out = append(out, pluginapi.ChannelStatus{ID: id, Name: s.names[id], Member: true})
	}
	return out, nil
}

func (s *namesSession) rename(id, name string) {
	s.mu.Lock()
	s.names[id] = name
	s.mu.Unlock()
}

func TestChannelNamesRefreshOnTTLRenameAndUnknownID(t *testing.T) {
	s := &namesSession{fixtureSession: &fixtureSession{mode: "poll"}, names: map[string]string{"CFIXTURE": "old", "COTHER": "other"}}
	r := makeRuntime(t, s.fixtureSession, fixtureHooks{})
	now := time.Unix(1800000000, 0)
	r.Env.Now = func() time.Time { return now }
	ctx := context.Background()
	watched := []string{"CFIXTURE"}

	r.refreshNames(ctx, s, watched)
	if r.ChannelName("CFIXTURE") != "old" {
		t.Fatal("first refresh", r.ChannelName("CFIXTURE"))
	}
	// Within the TTL nothing is re-read.
	s.rename("CFIXTURE", "renamed")
	now = now.Add(10 * time.Minute)
	r.refreshNames(ctx, s, watched)
	if r.ChannelName("CFIXTURE") != "old" || len(s.asked) != 1 {
		t.Fatal("refreshed inside the TTL", s.asked)
	}
	// A rename event queues a refresh; the old name stays until it runs.
	if !r.enqueue(pluginapi.Event{Channel: "CFIXTURE", Kind: pluginapi.EventChannel}) || r.Queue.Len() != 0 {
		t.Fatal("rename event must not enter the capture queue")
	}
	if r.ChannelName("CFIXTURE") != "old" {
		t.Fatal("rename hid the old name before refresh")
	}
	r.refreshNames(ctx, s, watched)
	if r.ChannelName("CFIXTURE") != "renamed" {
		t.Fatal("rename event did not refresh", r.ChannelName("CFIXTURE"))
	}
	// After the TTL a silent rename is picked up.
	s.rename("CFIXTURE", "renamed-again")
	now = now.Add(NameTTL + time.Second)
	r.refreshNames(ctx, s, watched)
	if r.ChannelName("CFIXTURE") != "renamed-again" {
		t.Fatal("TTL refresh", r.ChannelName("CFIXTURE"))
	}
	// An id shown without a name is looked up on the next refresh.
	if r.ChannelName("COTHER") != "" {
		t.Fatal("unknown id had a name")
	}
	now = now.Add(nameRetry)
	r.refreshNames(ctx, s, watched)
	if r.ChannelName("COTHER") != "other" || !slices.Contains(s.asked[len(s.asked)-1], "COTHER") {
		t.Fatal("unknown id not refreshed", s.asked)
	}
}
