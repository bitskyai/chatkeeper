package slack_test

import (
	"context"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A saved app token Slack refuses is reported in plain words, and cleared
// once the connection opens.
func TestRefusedAppTokenIsReported(t *testing.T) {
	fake := slacktest.New(t)
	fake.RefuseSocket("invalid_auth")
	ws := pluginapi.Workspace{Settings: pluginapi.Settings(`{"team_id":"TFIXTURE"}`)}
	s, e := (slack.Plugin{}).NewSession(context.Background(), ws, pluginapi.Env{HTTP: fake.Client(), Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic", "app_token": "xapp-synthetic"}})
	if e != nil {
		t.Fatal(e)
	}
	failer, ok := s.(pluginapi.RealtimeFailer)
	if !ok {
		t.Fatal("session does not report live connection failures")
	}
	if got := failer.RealtimeFailure(); got != "" {
		t.Fatalf("failure before any attempt: %q", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Start(ctx, func(pluginapi.Event) bool { return true }) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Start did not stop")
		}
	}()
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if failer.RealtimeFailure() == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("failure = %q, want %q", failer.RealtimeFailure(), want)
	}
	wait("Slack did not accept the app token (xapp-): invalid_auth.")
	if up, _ := s.(pluginapi.RealtimeReporter).RealtimeStatus(); up {
		t.Fatal("refused connection reported as connected")
	}
	fake.RefuseSocket("")
	wait("")
	deadline := time.Now().Add(10 * time.Second)
	for !fake.Connected() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !fake.Connected() {
		t.Fatal("connection did not open after the token was accepted")
	}
}
