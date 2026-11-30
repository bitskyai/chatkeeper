package slack_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Each refusal reads as one plain sentence with the page that fixes it;
// the paste box is offered only when a new token fixes it.
func TestLiveFailureWording(t *testing.T) {
	const team, app = "TFIXTURE", "AFIXTURE"
	basic := slack.AppSettingsURL(team, app, "general")
	socket := slack.AppSettingsURL(team, app, "socket-mode")
	for _, c := range []struct {
		code, text, code2 string
		links             []string
		paste             bool
	}{
		{"not_allowed_token_type", "That is not an app token. Copy the App-Level Token (starts with xapp-) from Basic Information.", "", []string{basic}, true},
		{"missing_scope", "The app token needs the connections:write permission. Create a new app-level token with connections:write in Basic Information.", "", []string{basic}, true},
		{"invalid_auth", "This app token no longer works. Create a new one in Basic Information.", "", []string{basic}, true},
		{"token_revoked", "This app token no longer works. Create a new one in Basic Information.", "", []string{basic}, true},
		{"token_expired", "This app token no longer works. Create a new one in Basic Information.", "", []string{basic}, true},
		{"not_authed", "This app token no longer works. Create a new one in Basic Information.", "", []string{basic}, true},
		{"account_inactive", "This app token no longer works. Create a new one in Basic Information.", "", []string{basic}, true},
		{"socket_mode_disabled", "Turn on Socket Mode in your Slack app settings.", "", []string{socket}, false},
		{"ratelimited", "Slack is busy right now. ChatKeeper tries the live connection again in a minute.", "", nil, false},
		{"something_new", "Slack would not open the live connection. Check that Socket Mode is on and the app token is current.", "something_new", []string{socket, basic}, false},
	} {
		t.Run(c.code, func(t *testing.T) {
			got := slack.LiveFailure(c.code, team, app)
			if got.Text != c.text || got.Code != c.code2 || got.Paste != c.paste {
				t.Fatalf("got %+v", got)
			}
			if len(got.Links) != len(c.links) {
				t.Fatalf("links = %+v, want %v", got.Links, c.links)
			}
			for i, l := range got.Links {
				if l.URL != c.links[i] || l.Label == "" {
					t.Fatalf("link %d = %+v, want %s", i, l, c.links[i])
				}
			}
			if c.code2 == "" && strings.Contains(got.Text, c.code) {
				t.Fatalf("known code %s shown raw: %q", c.code, got.Text)
			}
		})
	}
	// Without the app's id the links fall back to the list of apps.
	if l := slack.LiveFailure("missing_scope", team, "").Links[0]; l.URL != slack.AppsURL || l.Label != "Open your Slack apps" {
		t.Fatalf("fallback link = %+v", l)
	}
}

// A saved app token Slack refuses is reported in plain words, and cleared
// once the connection opens.
func TestRefusedAppTokenIsReported(t *testing.T) {
	fake := slacktest.New(t)
	fake.RefuseSocket("invalid_auth")
	ws := pluginapi.Workspace{Settings: pluginapi.Settings(`{"team_id":"TFIXTURE","app_id":"AFIXTURE"}`)}
	s, e := (slack.Plugin{}).NewSession(context.Background(), ws, pluginapi.Env{HTTP: fake.Client(), Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic", "app_token": "xapp-synthetic"}})
	if e != nil {
		t.Fatal(e)
	}
	failer, ok := s.(pluginapi.RealtimeFailer)
	if !ok {
		t.Fatal("session does not report live connection failures")
	}
	if got := failer.RealtimeFailure(); got.Text != "" {
		t.Fatalf("failure before any attempt: %+v", got)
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
			if failer.RealtimeFailure().Text == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("failure = %+v, want %q", failer.RealtimeFailure(), want)
	}
	wait("This app token no longer works. Create a new one in Basic Information.")
	if f := failer.RealtimeFailure(); !f.Paste || len(f.Links) != 1 || f.Links[0].URL != slack.AppSettingsURL("TFIXTURE", "AFIXTURE", "general") {
		t.Fatalf("failure lacks its fix: %+v", f)
	}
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
