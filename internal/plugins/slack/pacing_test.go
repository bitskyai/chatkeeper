package slack

import (
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"testing"
	"time"
)

func TestCapturePacingLargeWorkspace(t *testing.T) {
	for _, tc := range []struct {
		channels   int
		base, want time.Duration
	}{{40, 30 * time.Second, 96 * time.Second}, {40, 2 * time.Minute, 2 * time.Minute}, {0, 2 * time.Minute, 2 * time.Minute}, {100, 2 * time.Minute, 4 * time.Minute}} {
		got, why := nextCapture(pluginapi.Workspace{}, tc.channels, tc.base)
		if got != tc.want || (got > tc.base && why == "") || (got == tc.base && why != "") {
			t.Fatalf("%+v: %v %q", tc, got, why)
		}
	}
}

func TestCapturePaceUsesSelectedOrJoinedChannels(t *testing.T) {
	ws := pluginapi.Workspace{Channels: make([]string, 40), PollInterval: 30 * time.Second}
	env := pluginapi.Env{}
	facts := pluginapi.WorkspaceFacts{Rate: pluginapi.RateState{Until: time.Unix(1000, 0), Method: "users.list"}}
	got := capturePace(ws, env, facts)
	if got.Rate.CaptureEvery != 96*time.Second || got.Rate.CaptureWhy == "" || got.Rate.Until != facts.Rate.Until {
		t.Fatalf("pacing lost slowdown or notice: %+v", got.Rate)
	}
	ws.AutoChannels = true
	for range 40 {
		facts.Channels = append(facts.Channels, pluginapi.Choice{Group: "member"})
	}
	for range 100 {
		facts.Channels = append(facts.Channels, pluginapi.Choice{Group: "public"})
	}
	if got := capturePace(ws, env, facts); got.Rate.CaptureEvery != 96*time.Second {
		t.Fatalf("counted unwatched channels: %+v", got.Rate)
	}
	env.Credentials = pluginapi.Credentials{"app_token": "xapp-synthetic"}
	if got := capturePace(ws, env, facts); got.Rate.CaptureWhy != "" {
		t.Fatal("instant mode stretched", got.Rate)
	}
}
