package slack

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// noChannels makes the fake workspace one where the app is in no channel
// until in is set, like an app that was only just installed.
func noChannels(fake *slacktest.Server) (in *atomic.Bool) {
	in = &atomic.Bool{}
	fake.Overrides["conversations.list"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"channels":[{"id":"CFIXTURE","name":"fixture","context_team_id":"TFIXTURE","is_member":%t}]}`, in.Load())
	}
	fake.Overrides["users.conversations"] = func(w http.ResponseWriter, r *http.Request) {
		if in.Load() {
			fmt.Fprint(w, `{"ok":true,"channels":[{"id":"CFIXTURE","name":"fixture","context_team_id":"TFIXTURE"}]}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"channels":[]}`)
	}
	return in
}

// A workflow that watches every channel ChatKeeper is in cannot start while
// it is in none. The report says so, and how to add the app, from the stored
// facts alone; a workspace with chosen channels, or one channel, has no such
// line.
func TestCapabilityReportSaysWhenTheAppIsInNoChannel(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	in := noChannels(fake)
	ws, env := bigEnv(fake)
	ws.Channels, ws.AutoChannels = nil, true
	view(ws, env)
	refreshing.settle()
	listed := fake.Calls("conversations.list") + fake.Calls("users.conversations")
	got, ok := capability(capabilities(context.Background(), ws, env), capChannels)
	if !ok || got.State != pluginapi.CapabilityUnavailable {
		t.Fatalf("no line for an app in no channel: %+v", got)
	}
	if want := "ChatKeeper isn't in any channel yet, so it can't see reactions there. In Slack, open a channel and type /invite @ChatKeeper."; got.Why != want {
		t.Fatalf("got %q, want %q", got.Why, want)
	}
	if got.FixLabel != "Pick channels" || got.FixURL != "/workflow?open=channels&workspace=fixture" {
		t.Fatalf("fix: %q %q", got.FixLabel, got.FixURL)
	}
	if again := fake.Calls("conversations.list") + fake.Calls("users.conversations"); again != listed {
		t.Fatalf("the report asked Slack %d times", again-listed)
	}

	chosen := ws
	chosen.Channels, chosen.AutoChannels = []string{"CFIXTURE"}, false
	if c, ok := capability(capabilities(context.Background(), chosen, env), capChannels); ok {
		t.Fatalf("chosen channels: %+v", c)
	}

	// Once the app is in a channel and the list was read again, the line goes.
	in.Store(true)
	if e := (Plugin{}).Refresh(context.Background(), ws, env, pluginapi.FactChannels); e != nil {
		t.Fatal(e)
	}
	if c, ok := capability(capabilities(context.Background(), ws, env), capChannels); ok {
		t.Fatalf("in a channel: %+v", c)
	}
}

// The instruction names the app as the workspace knows it.
func TestNoChannelLineUsesTheAppsOwnName(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	noChannels(fake)
	fake.Overrides["bots.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"bot":{"id":"BFIXTURE","app_id":"AFIXTURE","name":"Fixture Keeper"}}`)
	}
	ws, env := bigEnv(fake)
	ws.Channels, ws.AutoChannels = nil, true
	view(ws, env)
	refreshing.settle()
	got, _ := capability(capabilities(context.Background(), ws, env), capChannels)
	if !strings.HasSuffix(got.Why, "type /invite @Fixture Keeper.") {
		t.Fatalf("got %q", got.Why)
	}
}
