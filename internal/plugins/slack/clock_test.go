package slack_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The platform's clock is the Date of an answer to a request sent for it,
// one second later (the header drops the fraction); an answer a cache
// stored, or one without a usable date, is refused.
func TestPlatformNow(t *testing.T) {
	var p pluginapi.Plugin = slack.Plugin{}
	clock, ok := p.(pluginapi.Clock)
	if !ok {
		t.Fatal("the plugin has no clock")
	}
	at := time.Date(2031, 5, 6, 7, 8, 9, 0, time.UTC)
	for name, tc := range map[string]struct {
		date, age string
		want      time.Time
	}{
		"dated":      {date: at.Format(http.TimeFormat), want: at.Add(time.Second)},
		"age zero":   {date: at.Format(http.TimeFormat), age: "0", want: at.Add(time.Second)},
		"from cache": {date: at.Format(http.TimeFormat), age: "12"},
		"bad date":   {date: "yesterday"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := slacktest.New(t)
			fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Date", tc.date)
				if tc.age != "" {
					w.Header().Set("Age", tc.age)
				}
				fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UBOT"}`)
			}
			env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()}
			got, e := clock.PlatformNow(context.Background(), pluginapi.Workspace{ID: "fixture"}, env)
			if tc.want.IsZero() {
				if e == nil {
					t.Fatal("accepted", got)
				}
				return
			}
			if e != nil || !got.Equal(tc.want) {
				t.Fatal(got, e)
			}
		})
	}
	if _, e := clock.PlatformNow(context.Background(), pluginapi.Workspace{}, pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "not-a-token"}}); e == nil {
		t.Fatal("read the clock without a bot token")
	}
}

func TestPosted(t *testing.T) {
	clock := pluginapi.Clock(slack.Plugin{})
	got, ok := clock.Posted(pluginapi.Key{Channel: "CFIXTURE", RootTS: "1700000000.250000"})
	if !ok || !got.Equal(time.Unix(1700000000, 250000000)) {
		t.Fatal(got, ok)
	}
	for _, ts := range []string{"", "soon", "1700000000", "0.000001", "-5.000001", "1700000000.25x"} {
		if at, ok := clock.Posted(pluginapi.Key{Channel: "CFIXTURE", RootTS: ts}); ok {
			t.Error("a time was read from", ts, at)
		}
	}
}

// A live event names the reaction it says was added, never one removed.
func TestEventNamesAddedReaction(t *testing.T) {
	item := map[string]any{"type": "message", "channel": "CFIXTURE", "ts": "100.000001"}
	for raw, want := range map[string]string{"reaction_added": "+1", "reaction_removed": ""} {
		got := slack.Event(pluginapi.Message{"type": raw, "reaction": "+1::skin-tone-3", "item": item})
		if got.Kind != "reaction" || got.Reaction != want {
			t.Error(raw, got)
		}
	}
}
