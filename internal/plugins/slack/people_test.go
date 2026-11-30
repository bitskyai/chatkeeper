package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Who > People and Who > Apps & bots (design §2.3, #91): people are listed
// as people, apps and bots as bots, and nobody who cannot be told to react.
func TestMemberChoiceListsPeopleAndBots(t *testing.T) {
	for _, c := range []struct {
		member string
		want   pluginapi.Choice
		listed bool
	}{
		{`{"id":"UMEMBER","name":"ana","profile":{"display_name":"Ana"}}`, pluginapi.Choice{ID: "UMEMBER", Label: "Ana (@ana)"}, true},
		{`{"id":"UDEPLOY","name":"deploy_bot","real_name":"Deploy Bot","is_bot":true,"profile":{"real_name":"Deploy Bot","api_app_id":"AFIXTURE2"}}`, pluginapi.Choice{ID: "UDEPLOY", Label: "Deploy Bot", Group: pluginapi.KindBot}, true},
		{`{"id":"UAPP","name":"standup","is_app_user":true,"profile":{"display_name":"Standup"}}`, pluginapi.Choice{ID: "UAPP", Label: "Standup", Group: pluginapi.KindBot}, true},
		{`{"id":"UBARE","name":"alerts","is_bot":true}`, pluginapi.Choice{ID: "UBARE", Label: "alerts", Group: pluginapi.KindBot}, true},
		// Another app may be called ChatKeeper: names decide nothing.
		{`{"id":"UOTHERCK","name":"chatkeeper","real_name":"ChatKeeper","is_bot":true,"profile":{"real_name":"ChatKeeper","bot_id":"BOTHER","api_app_id":"AOTHER"}}`, pluginapi.Choice{ID: "UOTHERCK", Label: "ChatKeeper", Group: pluginapi.KindBot}, true},
		// Never listed: deleted people and bots, Slackbot, Workflow Builder's
		// bots, malformed ids and this app's own bot, by its user id, its bot
		// id or its app id, whatever it has been renamed to.
		{`{"id":"UGONE","name":"gone","deleted":true}`, pluginapi.Choice{}, false},
		{`{"id":"UOLDBOT","name":"old_bot","is_bot":true,"deleted":true}`, pluginapi.Choice{}, false},
		{`{"id":"USLACKBOT","name":"slackbot","real_name":"Slackbot","is_bot":false}`, pluginapi.Choice{}, false},
		{`{"id":"UFLOW","name":"flow","is_bot":true,"is_workflow_bot":true}`, pluginapi.Choice{}, false},
		{`{"id":"not-an-id","name":"x"}`, pluginapi.Choice{}, false},
		{`{"id":"UBOT","name":"archive_helper","real_name":"Archive Helper","is_bot":true,"profile":{"real_name":"Archive Helper"}}`, pluginapi.Choice{}, false},
		{`{"id":"UCK2","name":"renamed","is_bot":true,"profile":{"display_name":"Renamed","bot_id":"BFIXTURE"}}`, pluginapi.Choice{}, false},
		{`{"id":"UCK3","name":"renamed_again","is_app_user":true,"profile":{"api_app_id":"AFIXTURE"}}`, pluginapi.Choice{}, false},
	} {
		var u map[string]any
		if e := json.Unmarshal([]byte(c.member), &u); e != nil {
			t.Fatal(e)
		}
		got, listed := memberChoice(u, self{"UBOT": true, "BFIXTURE": true, "AFIXTURE": true})
		if listed != c.listed || got != c.want {
			t.Errorf("%s: %+v %v, want %+v %v", c.member, got, listed, c.want, c.listed)
		}
	}
}

// The people fact carries each bot's kind and Slack's APP badge, and the
// old people list (SetupPeople) offers the same members.
func TestFactsCarryBotsWithTheirBadge(t *testing.T) {
	fake := slacktest.New(t)
	fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"members":[
			{"id":"UOWNER","name":"owner","profile":{"display_name":"Fixture owner"}},
			{"id":"UDEPLOY","name":"deploy_bot","real_name":"Deploy Bot","is_bot":true},
			{"id":"UBOT","name":"renamed_keeper","real_name":"Renamed Keeper","is_bot":true,"profile":{"bot_id":"BFIXTURE"}},
			{"id":"USLACKBOT","name":"slackbot"}]}`)
	}
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()}
	got := Plugin{}.Facts(context.Background(), pluginapi.Workspace{ID: "fixture"}, env)
	want := []pluginapi.Person{
		{ID: "UDEPLOY", Label: "Deploy Bot", Kind: pluginapi.KindBot, Badge: "APP"},
		{ID: "UOWNER", Label: "Fixture owner (@owner)", Kind: pluginapi.KindPerson},
	}
	if !slices.Equal(got.People, want) {
		t.Fatalf("%+v", got.People)
	}
	// Self includes auth.test IDs and the app ID saved from bots.info.
	if !slices.Equal(got.Self, []string{"AFIXTURE", "BFIXTURE", "UBOT"}) {
		t.Fatalf("self: %v", got.Self)
	}
	people, e := Plugin{}.SetupPeople(context.Background(), nil, env)
	if e != nil || len(people) != 2 || people[0].ID != "UDEPLOY" || people[1].ID != "UOWNER" {
		t.Fatalf("%v %+v", e, people)
	}
}

// The picker finds the emoji a workflow uses by what they mean.
func TestStandardEmojiSearchWords(t *testing.T) {
	words := map[string]string{}
	for _, c := range StandardEmoji() {
		words[c.ID] = c.Keywords
	}
	for name, want := range map[string][]string{
		"file_cabinet":           {"file_cabinet", "archive"},
		"recycle":                {"recycle", "recycling", "symbol"},
		"wastebasket":            {"delete", "trash"},
		"hourglass_flowing_sand": {"wait"},
		"+1":                     {"thumbsup", "thumbs"},
	} {
		got := strings.Fields(words[name])
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", name, words[name], w)
			}
		}
	}
	for name := range emojiWords {
		if Glyph(name) == "" {
			t.Errorf("search words for %q, which is not a standard emoji", name)
		}
	}
}
