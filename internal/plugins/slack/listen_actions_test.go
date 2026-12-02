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
// delete (#138): steps reach the host, and a trigger reaction is handed to
// the sink as Start would hand it, never dropped (#148). Its first
// connection asks for no check of everything.
func TestListenActionsTakesStepsAndHandsOnEvents(t *testing.T) {
	fake := slacktest.New(t)
	d := recordDispatch{make(chan pluginapi.ActionRequest, 1)}
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", appToken: "xapp-synthetic", actions: d, triggers: map[string]bool{"bookmark": true}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ready := make(chan struct{}, 4)
	events := make(chan pluginapi.Event, 4)
	sink := func(e pluginapi.Event) bool { events <- e; return true }
	go func() { done <- s.ListenActions(ctx, sink, func() { ready <- struct{}{} }) }()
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
	select {
	case e := <-events:
		if e.Kind != "reaction" || e.Channel != "CFIXTURE" {
			t.Fatal("handed on", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the reaction was dropped")
	}
	select {
	case e := <-events:
		t.Fatal("handed on more than the reaction", e)
	default:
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
	if e := s.ListenActions(context.Background(), nil, nil); !errors.Is(e, pluginapi.ErrUnsupported) || fake.Calls("apps.connections.open") != 0 {
		t.Fatal(e, fake.Calls("apps.connections.open"))
	}
}

// Around a delete capture's connection and the stand-in are both open, and
// Slack may send an event again to the other one. It is handed on once.
func TestEventOnBothConnectionsHandedOnOnce(t *testing.T) {
	fake := slacktest.New(t)
	app := "xapp-synthetic-once"
	capture := &Session{client: NewClient("xoxb-synthetic-once", fake.Client()), team: "TFIXTURE", appToken: app}
	standIn := &Session{client: NewClient("xoxb-synthetic-once", fake.Client()), team: "TFIXTURE", appToken: app, actions: recordDispatch{make(chan pluginapi.ActionRequest, 1)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan pluginapi.Event, 16)
	sink := func(e pluginapi.Event) bool {
		if e.Kind != "backfill" {
			events <- e
		}
		return true
	}
	go func() { _ = capture.Start(ctx, sink) }()
	for deadline := time.Now().Add(10 * time.Second); fake.Live() != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("capture never connected")
		}
	}
	ready := make(chan struct{}, 1)
	go func() { _ = standIn.ListenActions(ctx, sink, func() { ready <- struct{}{} }) }()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("the stand-in never connected")
	}
	reaction := map[string]any{"type": "reaction_added", "reaction": "bookmark", "item": map[string]any{"type": "message", "channel": "CFIXTURE", "ts": "102.000001"}}
	fake.EmitEverywhere("TFIXTURE", "Ev-synthetic-1", reaction)
	fake.EmitEverywhere("TFIXTURE", "Ev-synthetic-2", reaction)
	for deadline := time.Now().Add(5 * time.Second); fake.Acknowledgements() < 4; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("acknowledged", fake.Acknowledgements())
		}
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(events); n != 2 {
		t.Fatal("two events sent to two connections handed on", n, "times")
	}
}
