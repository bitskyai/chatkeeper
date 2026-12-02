package slack

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var _ pluginapi.ActionListener = (*Session)(nil)

// ListenActions is the connection kept open while capture is stopped for a
// delete (#138): steps reach the host, and a trigger reaction, which Start
// would look up and hand to capture, is neither read nor delivered.
func TestListenActionsTakesStepsAndNothingElse(t *testing.T) {
	fake := slacktest.New(t)
	d := recordDispatch{make(chan pluginapi.ActionRequest, 1)}
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", appToken: "xapp-synthetic", actions: d, triggers: map[string]bool{"bookmark": true}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ready := make(chan struct{}, 4)
	go func() { done <- s.ListenActions(ctx, func() { ready <- struct{}{} }) }()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("never said it was ready")
	}
	if !fake.Connected() {
		t.Fatal("ready before Slack's hello")
	}
	fake.Emit("TFIXTURE", map[string]any{"type": "reaction_added", "reaction": "bookmark", "item": map[string]any{"type": "message", "channel": "CFIXTURE", "ts": "101.000001"}})
	fake.Emit("TFIXTURE", map[string]any{"type": "function_executed", "function": map[string]any{"callback_id": pluginapi.ActionSearchArchive}, "inputs": map[string]any{"query": "synthetic"}, "function_execution_id": "FxListen", "bot_access_token": "xwfp-synthetic"})
	select {
	case r := <-d.reqs:
		if r.Action != pluginapi.ActionSearchArchive || r.Query != "synthetic" {
			t.Fatal("step", r.Action, r.Query)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the step never reached the host")
	}
	// The reaction came first on the same connection, so it was handled.
	// The fake counts an ACK when it reads it, which may be after the step
	// reached the host.
	for deadline := time.Now().Add(3 * time.Second); fake.Acknowledgements() != 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("acknowledged", fake.Acknowledgements())
		}
	}
	if n := fake.Calls("conversations.replies"); n != 0 {
		t.Fatal("a capture event was read while capture is stopped", n)
	}
	cancel()
	select {
	case e := <-done:
		if !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("listening did not end with its context")
	}
}

// Without steps there is nothing to listen for.
func TestListenActionsNeedsSteps(t *testing.T) {
	fake := slacktest.New(t)
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", appToken: "xapp-synthetic"}
	if e := s.ListenActions(context.Background(), nil); !errors.Is(e, pluginapi.ErrUnsupported) || fake.Calls("apps.connections.open") != 0 {
		t.Fatal(e, fake.Calls("apps.connections.open"))
	}
}
