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

// The newest message of a channel is asked for with no upper bound of the
// answering server's clock, and read exactly; an answer that cannot be read
// is refused, and an empty channel has none.
func TestNewest(t *testing.T) {
	var p pluginapi.Plugin = slack.Plugin{}
	order, ok := p.(pluginapi.ChannelOrder)
	if !ok {
		t.Fatal("the plugin does not order its channels")
	}
	fake := slacktest.New(t)
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()}
	answer := `{"ok":true,"messages":[{"ts":"1700000000.250001"}]}`
	var latest string
	fake.Overrides["conversations.history"] = func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		latest = r.FormValue("latest")
		fmt.Fprint(w, answer)
	}
	got, e := order.Newest(context.Background(), pluginapi.Workspace{}, env, "CFIXTURE")
	if e != nil || !got.Equal(time.Unix(1700000000, 250001000)) {
		t.Fatal(got, e)
	}
	if at, ok := order.Posted(pluginapi.Key{RootTS: latest}); !ok || at.Before(time.Unix(9999999999, 0)) {
		t.Fatal("the request is bounded by a time that messages can pass:", latest)
	}
	answer = `{"ok":true,"messages":[]}`
	if got, e = order.Newest(context.Background(), pluginapi.Workspace{}, env, "CFIXTURE"); e != nil || !got.IsZero() {
		t.Fatal("empty channel:", got, e)
	}
	for _, bad := range []string{`{"ok":true}`, `{"ok":true,"messages":[{"ts":"soon"}]}`, `{"ok":true,"messages":[{}]}`, `{"ok":false,"error":"channel_not_found"}`} {
		answer = bad
		if got, e := order.Newest(context.Background(), pluginapi.Workspace{}, env, "CFIXTURE"); e == nil {
			t.Error("an answer that proves nothing was read:", bad, got)
		}
	}
	if _, e := order.Newest(context.Background(), pluginapi.Workspace{}, pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "not-a-token"}}, "CFIXTURE"); e == nil {
		t.Fatal("read without a bot token")
	}
}

func TestPosted(t *testing.T) {
	order := pluginapi.ChannelOrder(slack.Plugin{})
	got, ok := order.Posted(pluginapi.Key{Channel: "CFIXTURE", RootTS: "1700000000.250000"})
	if !ok || !got.Equal(time.Unix(1700000000, 250000000)) {
		t.Fatal(got, ok)
	}
	for _, ts := range []string{"", "soon", "1700000000", "0.000001", "-5.000001", "1700000000.25x"} {
		if at, ok := order.Posted(pluginapi.Key{Channel: "CFIXTURE", RootTS: ts}); ok {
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
