package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func TestMemberLabelNeverShowsEmptyHandle(t *testing.T) {
	for _, tc := range []struct {
		user map[string]any
		want string
	}{
		{map[string]any{"id": "UOWNER", "profile": map[string]any{"display_name": "Fixture owner"}}, "Fixture owner"},
		{map[string]any{"id": "UOWNER", "name": "owner", "profile": map[string]any{"display_name": "Fixture owner"}}, "Fixture owner (@owner)"},
		{map[string]any{"id": "UOWNER", "name": "owner", "profile": map[string]any{"display_name": "owner"}}, "owner"},
		{map[string]any{"id": "UOWNER", "name": "owner"}, "@owner"},
		{map[string]any{"id": "UOWNER"}, "UOWNER"},
	} {
		if got := memberLabel(tc.user); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.user, got, tc.want)
		}
	}
}

func TestCleanupSetupListsChannelsByName(t *testing.T) {
	fake := slacktest.New(t)
	settings, _ := json.Marshal(map[string]any{"team_id": "TFIXTURE", "app_id": "AFIXTURE"})
	setup, e := Plugin{}.CleanupSetup(context.Background(), pluginapi.Workspace{ID: "fixture", Settings: settings}, pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	if len(setup.Channels) != 2 || setup.Channels[0] != (pluginapi.Choice{ID: "CFIXTURE", Label: "#fixture", Group: "member", Keywords: "fixture"}) || setup.Channels[1].Label != "#fixture-other" || setup.Channels[1].Group == "member" {
		t.Fatalf("%+v", setup.Channels)
	}
	for _, m := range setup.Members {
		if m.Label == "" || m.Label != "Fixture owner" {
			t.Fatalf("%+v", m)
		}
	}
}

// People and, since #91, apps and bots; never deleted accounts, Slackbot or
// Workflow Builder's bots.
func TestPeopleListLeavesOutDeletedUsersAndSlackbot(t *testing.T) {
	fake := slacktest.New(t)
	fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"members":[
			{"id":"USLACKBOT","name":"slackbot","real_name":"Slackbot"},
			{"id":"UBOT","name":"fixture_bot","is_bot":true},
			{"id":"UAPP","name":"fixture_app","is_app_user":true},
			{"id":"UFLOW","name":"fixture_flow","is_workflow_bot":true},
			{"id":"UGONE","name":"gone","deleted":true},
			{"id":"UMEMBER","name":"member","is_bot":false,"deleted":false},
			{"id":"UOWNER","name":"owner","profile":{"display_name":"Fixture owner"}}]}`)
	}
	people, e := Plugin{}.SetupPeople(context.Background(), pluginapi.SetupState{}, pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	if len(people) != 4 || people[0] != (pluginapi.Choice{ID: "UMEMBER", Label: "@member"}) || people[1] != (pluginapi.Choice{ID: "UOWNER", Label: "Fixture owner (@owner)"}) ||
		people[2] != (pluginapi.Choice{ID: "UAPP", Label: "fixture_app", Group: pluginapi.KindBot}) || people[3] != (pluginapi.Choice{ID: "UBOT", Label: "fixture_bot", Group: pluginapi.KindBot}) {
		t.Fatalf("%+v", people)
	}
}
