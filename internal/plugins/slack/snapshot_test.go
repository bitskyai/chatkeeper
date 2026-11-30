package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The plugin implements every optional contract the scaffold declares.
var (
	_ pluginapi.FactReader         = Plugin{}
	_ pluginapi.CapabilityReporter = Plugin{}
	_ pluginapi.CapturePacer       = Plugin{}
)

// Facts returns exactly what the pickers read from Slack directly: the same
// people, the same channels and the same emoji, now from the stored copy.
func TestFactsMatchTheDirectoryReadDirectly(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"members":[
			{"id":"USLACKBOT","name":"slackbot","real_name":"Slackbot"},
			{"id":"UBOT","name":"fixture_bot","is_bot":true},
			{"id":"UGONE","name":"gone","deleted":true},
			{"id":"UZED","name":"zed","profile":{"display_name":"Zed"}},
			{"id":"UMEMBER","name":"member"},
			{"id":"UOWNER","name":"owner","profile":{"display_name":"Fixture owner"}}]}`)
	}
	fake.Overrides["emoji.list"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"emoji":{"fixture_party":"https://emoji.slack-edge.com/TFIXTURE/fixture_party/0123456789abcdef.png","fixture_alias":"alias:fixture_party"}}`)
	}
	ctx := context.Background()
	settings, _ := json.Marshal(map[string]any{"team_id": "TFIXTURE", "app_id": "AFIXTURE"})
	ws := pluginapi.Workspace{ID: "fixture", Settings: settings}
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()}
	var state pluginapi.SetupState
	_ = json.Unmarshal(settings, &state)

	people, e := Plugin{}.SetupPeople(ctx, state, env)
	if e != nil || len(people) != 3 {
		t.Fatalf("%v %+v", e, people)
	}
	rule, e := Plugin{}.SetupRule(ctx, state, nil, env)
	if e != nil {
		t.Fatal(e)
	}
	var channels []pluginapi.Choice
	for _, ch := range rule.Choices {
		if ch.ID != "auto" {
			channels = append(channels, ch)
		}
	}
	reactions, e := reactionChoices(ctx, state, env)
	if e != nil || len(reactions.Choices) < 100 || reactions.Choices[0].Image == "" {
		t.Fatalf("%v: %d emoji, first %+v", e, len(reactions.Choices), reactions.Choices[:1])
	}

	got := Plugin{}.Facts(ctx, ws, env)
	if len(got.People) != len(people) {
		t.Fatalf("people: %+v, want %+v", got.People, people)
	}
	for i, p := range people {
		if got.People[i] != (pluginapi.Person{ID: p.ID, Label: p.Label, Title: p.Title, Kind: pluginapi.KindPerson}) {
			t.Errorf("person %d: %+v, want %+v", i, got.People[i], p)
		}
	}
	if len(channels) == 0 || !reflect.DeepEqual(got.Channels, channels) {
		t.Errorf("channels: %+v, want %+v", got.Channels, channels)
	}
	if len(got.Emoji) != len(reactions.Choices) {
		t.Fatalf("emoji: %d, want %d", len(got.Emoji), len(reactions.Choices))
	}
	for i, c := range reactions.Choices {
		e := got.Emoji[i]
		if e.Name != c.ID || e.Glyph != c.Glyph || e.Image != c.Image || e.Group != c.Group {
			t.Fatalf("emoji %d: %+v, want %+v", i, e, c)
		}
	}
	if got.Plan.State != pluginapi.PlanUnknown || !got.Rate.Until.IsZero() || len(got.Problems) != 0 {
		t.Errorf("plan %+v capabilities %+v rate %+v problems %+v", got.Plan, got.Capabilities, got.Rate, got.Problems)
	}
	for _, k := range []pluginapi.FactKind{pluginapi.FactPeople, pluginapi.FactChannels, pluginapi.FactEmoji} {
		if got.FetchedAt[k].IsZero() {
			t.Errorf("%s has no read time", k)
		}
	}
	if e := (Plugin{}).Refresh(ctx, ws, env, pluginapi.FactPeople); e != nil {
		t.Fatal(e)
	}
}

// The budget gate keeps token identity and caller priorities.
func TestBudgetGateKeepsTokenIdentityAndPriorities(t *testing.T) {
	fake := slacktest.New(t)
	// The frozen pass-through remains available to contract consumers.
	var pass callGate = openGate{}
	pass.Observe("users.list", time.Hour)
	if err := pass.Wait(context.Background(), "users.list", prioUser); err != nil {
		t.Fatal(err)
	}
	c := NewClient("xoxb-synthetic", fake.Client())
	if _, ok := gateFor("xoxb-synthetic").(*budgetGate); !ok {
		t.Fatalf("%T", gateFor("xoxb-synthetic"))
	}
	if gateFor("xoxb-synthetic") != gateFor("xoxb-synthetic") {
		t.Fatal("one token, two gates")
	}
	before := fake.Calls("auth.test")
	for range 3 {
		if _, e := c.Call(context.Background(), "auth.test", nil); e != nil {
			t.Fatal(e)
		}
	}
	if n := fake.Calls("auth.test") - before; n != 3 {
		t.Fatalf("3 calls became %d", n)
	}
	// An unmarked call is capture; a person's refresh comes first.
	if priorityOf(context.Background()) != prioCapture || priorityOf(withPriority(context.Background(), prioUser)) != prioUser || !(prioUser > prioCapture && prioCapture > prioBackground) {
		t.Fatal("priorities")
	}
	for _, base := range []time.Duration{0, 30 * time.Second, 2 * time.Minute} {
		if every, why := (Plugin{}).NextCapture(pluginapi.Workspace{}, 0, base); every != base || why != "" {
			t.Fatalf("%v became %v (%q)", base, every, why)
		}
	}
}

// Identity can arrive after the people record and can change independently.
// Rebuild the filtered list without another users.list request in either case.
func TestSnapshotPeopleFollowStoredIdentity(t *testing.T) {
	s := snapshotOf(pluginapi.Workspace{ID: "identity-cache", Settings: pluginapi.Settings(`{"app_id":"AFIXTURE"}`)}, pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, Facts: &memFacts{}})
	put := func(kind pluginapi.FactKind, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.store.Put(pluginapi.FactRecord{Workspace: s.id, Kind: kind, Version: factsVersion, FetchedAt: time.Now(), Data: seal(kindToken(kind, s.env), data)}); err != nil {
			t.Fatal(err)
		}
	}
	put(pluginapi.FactPeople, []map[string]any{
		{"id": "URENAMED", "name": "renamed", "is_bot": true, "profile": map[string]any{"bot_id": "BFIXTURE"}},
		{"id": "UAPPSELF", "name": "appself", "is_bot": true, "profile": map[string]any{"api_app_id": "AFIXTURE"}},
		{"id": "UOTHER", "name": "chatkeeper", "is_bot": true},
	})
	if got := s.people(); len(got) != 2 {
		t.Fatalf("before identity: %+v", got)
	}
	put(pluginapi.FactIdentity, identityFact{UserID: "UBOT", BotID: "BFIXTURE"})
	if got := s.people(); len(got) != 1 || got[0].ID != "UOTHER" {
		t.Fatalf("after identity: %+v", got)
	}
	put(pluginapi.FactIdentity, identityFact{UserID: "UOTHER"})
	if got := s.people(); len(got) != 1 || got[0].ID != "URENAMED" {
		t.Fatalf("changed identity: %+v", got)
	}
}

// A user joining the second queued background flight must get the next slot.
func TestUserRefreshPromotesQueuedBackgroundFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resetSnapshot(t)
		restore := SetBudgetClock(realBudgetClock{})
		defer restore()
		env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, Facts: &memFacts{},
			HTTP: &http.Client{Transport: route(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, ContentLength: -1, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true,"members":[{"id":"UFIXTURE","name":"fixture"}]}`))}, nil
			})}}
		g := gateFor("xoxb-synthetic").(*budgetGate)
		g.window = 10 * time.Second
		g.methods["users.list"] = &methodBudget{limit: 1, sent: []time.Time{time.Now()}}
		first := snapshotOf(pluginapi.Workspace{ID: "first"}, env)
		second := snapshotOf(pluginapi.Workspace{ID: "second"}, env)
		bg := withPriority(context.Background(), prioBackground)
		f1 := refreshing.start(bg, first, pluginapi.FactPeople)
		synctest.Wait()
		f2 := refreshing.start(bg, second, pluginapi.FactPeople)
		synctest.Wait()
		userDone := make(chan error, 1)
		go func() { userDone <- (Plugin{}).Refresh(context.Background(), second.ws, env, pluginapi.FactPeople) }()
		synctest.Wait()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		select {
		case err := <-userDone:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Error("user refresh did not complete in the next budget slot")
		}
		select {
		case <-f1.done:
			t.Error("queued background refresh completed before the user refresh")
		default:
		}
		<-f2.done
		<-f1.done
	})
}
