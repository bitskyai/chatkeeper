package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi/pluginapitest"
)

// resetSnapshot empties everything the snapshot keeps in the process, before
// and after a test, so one test's slow-downs and records are not another's.
func resetSnapshot(t *testing.T) {
	t.Helper()
	clear := func() {
		refreshing.settle()
		refreshing.mu.Lock()
		refreshing.tried = map[string]time.Time{}
		refreshing.mu.Unlock()
		ownFacts.mu.Lock()
		ownFacts.records = nil
		ownFacts.mu.Unlock()
		for _, m := range []*sync.Map{&built, &cooldowns, &slowdowns, &refused, &liveConnections, &executedSteps} {
			m.Range(func(k, _ any) bool { m.Delete(k); return true })
		}
	}
	clear()
	t.Cleanup(clear)
}

// testClock is a clock tests move by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock(t *testing.T) *testClock {
	c := &testClock{t: time.Now()}
	t.Cleanup(SetClock(c.Now))
	return c
}
func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// The acceptance workspace: 450 members on 3 pages, 250 channels on 2 pages
// of each of the two channel methods, and custom emoji.
const (
	bigMembers  = 450
	bigChannels = 250
	bigEmoji    = 300
)

func bigWorkspace(fake *slacktest.Server) {
	page := func(r *http.Request, total int) (from, to int, next string) {
		fmt.Sscanf(r.URL.Query().Get("cursor"), "page-%d", &from)
		to = min(from+200, total)
		if to < total {
			next = fmt.Sprintf("page-%d", to)
		}
		return from, to, next
	}
	fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
		from, to, next := page(r, bigMembers)
		members := []any{}
		for i := from; i < to; i++ {
			m := map[string]any{"id": fmt.Sprintf("UFIXTURE%04d", i), "name": fmt.Sprintf("person%04d", i), "profile": map[string]any{"display_name": fmt.Sprintf("Person %04d", i)}}
			if i < 3 {
				m["is_bot"] = true
			}
			members = append(members, m)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "members": members, "response_metadata": map[string]any{"next_cursor": next}})
	}
	channels := func(w http.ResponseWriter, r *http.Request) {
		from, to, next := page(r, bigChannels)
		list := []any{}
		for i := from; i < to; i++ {
			list = append(list, map[string]any{"id": fmt.Sprintf("CFIXTURE%04d", i), "name": fmt.Sprintf("channel-%04d", i), "is_member": i < 40})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channels": list, "response_metadata": map[string]any{"next_cursor": next}})
	}
	fake.Overrides["users.conversations"], fake.Overrides["conversations.list"] = channels, channels
	fake.Overrides["emoji.list"] = func(w http.ResponseWriter, r *http.Request) {
		emoji := map[string]string{}
		for i := range bigEmoji {
			emoji[fmt.Sprintf("custom-%04d", i)] = fmt.Sprintf("https://emoji.slack-edge.com/TFIXTURE/custom-%04d/0123456789abcdef.png", i)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "emoji": emoji})
	}
	fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"user":{"id":%q,"name":"ana","is_admin":true}}`, r.URL.Query().Get("user"))
	}
	fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "xoxp-") {
			w.Header().Set("X-OAuth-Scopes", "chat:write,users:read,channels:history,groups:history")
			fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UOWNER"}`)
			return
		}
		w.Header().Set("X-OAuth-Scopes", "channels:history,channels:read,users:read")
		fmt.Fprint(w, `{"ok":true,"team":"Fixture","team_id":"TFIXTURE","user_id":"UBOT","bot_id":"BFIXTURE"}`)
	}
	planOf(fake, `{"ok":true,"plan":"free"}`)
}

func planOf(fake *slacktest.Server, answer string) {
	fake.Overrides["team.billing.info"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, answer) }
}

// slackMethods are the methods a page could ever cause; capture's own are
// left out.
var slackMethods = []string{"users.list", "emoji.list", "users.conversations", "conversations.list", "team.billing.info", "auth.test", "bots.info", "users.info", "conversations.info"}

func callsOf(fake *slacktest.Server) map[string]int {
	out := map[string]int{}
	for _, m := range slackMethods {
		out[m] = fake.Calls(m)
	}
	return out
}

func bigEnv(fake *slacktest.Server) (pluginapi.Workspace, pluginapi.Env) {
	settings, _ := json.Marshal(map[string]any{"team_id": "TFIXTURE"})
	ws := pluginapi.Workspace{ID: "fixture", Settings: settings, Channels: []string{"CFIXTURE0001", "CFIXTURE0002"}}
	return ws, pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic", "cleanup_token": "xoxp-synthetic-owner"}, HTTP: fake.Client(), Facts: pluginapitest.NewMemFacts()}
}

// view is everything one open page reads on one poll.
func view(ws pluginapi.Workspace, env pluginapi.Env) pluginapi.WorkspaceFacts {
	ctx := context.Background()
	facts := Plugin{}.Facts(ctx, ws, env)
	Plugin{}.Capabilities(ctx, ws, env)
	Plugin{}.ProbeHealth(ctx, ws, env)
	Plugin{}.DeleteAccess(ctx, ws, env, env.Credentials["cleanup_token"])
	return facts
}

// Stage A: pages open for ten minutes cause no call of their own. What
// Slack sees is the refresher's schedule, the same with 1 tab and with 10:
// members and emoji once (kept an hour), channels at 0, 5 and 10 minutes.
func TestPagePollsNeverCallSlack(t *testing.T) {
	totals := map[int]map[string]int{}
	for _, tabs := range []int{1, 2, 10} {
		resetSnapshot(t)
		fake := slacktest.New(t)
		bigWorkspace(fake)
		clock := newTestClock(t)
		ws, env := bigEnv(fake)
		var last pluginapi.WorkspaceFacts
		for elapsed := time.Duration(0); elapsed <= 10*time.Minute; elapsed += 5 * time.Second {
			for range tabs {
				last = view(ws, env)
			}
			refreshing.settle()
			clock.Advance(5 * time.Second)
		}
		got := callsOf(fake)
		totals[tabs] = got
		if len(last.People) != bigMembers || len(last.Channels) != bigChannels || len(last.Emoji) < bigEmoji || last.Plan.State != pluginapi.PlanFree {
			t.Fatalf("%d tabs: people %d channels %d emoji %d plan %+v", tabs, len(last.People), len(last.Channels), len(last.Emoji), last.Plan)
		}
		// Full reads: members 3 calls, emoji 1, channels 2 calls per method.
		if got["users.list"] != 3 || got["emoji.list"] != 1 {
			t.Errorf("%d tabs: members were read %d/3 times and emoji %d times in ten minutes", tabs, got["users.list"], got["emoji.list"])
		}
		for _, m := range []string{"users.conversations", "conversations.list"} {
			if reads := got[m] / 2; got[m]%2 != 0 || reads < 1 || reads > 3 {
				t.Errorf("%d tabs: %s was called %d times (at most 3 reads of 2 calls)", tabs, m, got[m])
			}
		}
		if got["team.billing.info"] != 1 {
			t.Errorf("%d tabs: the plan was read %d times", tabs, got["team.billing.info"])
		}
	}
	for _, tabs := range []int{2, 10} {
		for _, m := range slackMethods {
			if totals[tabs][m] != totals[1][m] {
				t.Errorf("%s: %d calls with %d tabs, %d with one", m, totals[tabs][m], tabs, totals[1][m])
			}
		}
	}
	t.Logf("calls in ten minutes, any number of tabs: %v", totals[1])
}

// With no page open nothing is refreshed: after the first read there is no
// list call for ten minutes, and the next view is answered from the store.
func TestNoPageOpenMeansNoListCalls(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	clock := newTestClock(t)
	ws, env := bigEnv(fake)
	view(ws, env)
	refreshing.settle()
	first := callsOf(fake)
	for range 120 {
		clock.Advance(5 * time.Second)
		refreshing.settle()
	}
	if got := callsOf(fake); fmt.Sprint(got) != fmt.Sprint(first) {
		t.Fatalf("calls with no page open: %v, then %v", first, got)
	}
	// The view after the quiet time still shows the old lists at once.
	ended, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	if facts := (Plugin{}).Facts(ended, ws, env); len(facts.People) != bigMembers || len(facts.Channels) != bigChannels {
		t.Fatalf("old values not served: %d people, %d channels", len(facts.People), len(facts.Channels))
	}
	refreshing.settle()
}

// Twenty pages loading at once on a cold start cause one read per kind.
func TestColdStartReadsEachKindOnce(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	ws, env := bigEnv(fake)
	release := fake.Hold("users.list")
	var wg sync.WaitGroup
	results := make([]pluginapi.WorkspaceFacts, 20)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = view(ws, env)
		}()
	}
	time.Sleep(100 * time.Millisecond)
	release()
	wg.Wait()
	refreshing.settle()
	for i, facts := range results {
		if len(facts.People) != bigMembers || len(facts.Channels) != bigChannels || len(facts.Emoji) < bigEmoji {
			t.Fatalf("load %d: people %d channels %d emoji %d", i, len(facts.People), len(facts.Channels), len(facts.Emoji))
		}
	}
	want := map[string]int{"users.list": 3, "emoji.list": 1, "users.conversations": 2, "conversations.list": 2, "team.billing.info": 1, "bots.info": 1, "users.info": 1, "conversations.info": 2}
	got := callsOf(fake)
	for m, n := range want {
		if got[m] != n {
			t.Errorf("%s: %d calls for 20 simultaneous loads, want %d", m, got[m], n)
		}
	}
}

// A 429 is published as the slow-down state with its resume time, stops
// background refreshes while it lasts, and clears itself.
func TestSlowDownIsPublishedAndClearsItself(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	clock := newTestClock(t)
	ws, env := bigEnv(fake)
	view(ws, env)
	refreshing.settle()
	fake.Overrides["conversations.history"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "40")
		w.WriteHeader(429)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, e := NewClient("xoxb-synthetic", fake.Client()).Call(ctx, "conversations.history", nil); !errors.Is(e, errRateLimited) {
		t.Fatal(e)
	}
	facts := view(ws, env)
	if want := clock.Now().Add(40 * time.Second); !facts.Rate.Until.Equal(want) || facts.Rate.Method != "conversations.history" {
		t.Fatalf("rate %+v, want until %v", facts.Rate, want)
	}
	// Channels go stale while Slack makes us wait: nothing is asked.
	before := callsOf(fake)
	clock.Advance(30 * time.Second)
	keptFor[pluginapi.FactChannels] = time.Second
	defer func() { keptFor[pluginapi.FactChannels] = 5 * time.Minute }()
	view(ws, env)
	refreshing.settle()
	if got := callsOf(fake); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Fatalf("refreshed during a slow-down: %v, then %v", before, got)
	}
	clock.Advance(11 * time.Second)
	if facts = view(ws, env); !facts.Rate.Until.IsZero() || facts.Rate.Method != "" {
		t.Fatalf("the slow-down did not clear: %+v", facts.Rate)
	}
	refreshing.settle()
	if got := callsOf(fake); got["users.conversations"] == before["users.conversations"] {
		t.Fatal("after the slow-down the stale channels were not refreshed")
	}

	// More than three in ten minutes names the usual cause and its fix.
	if _, ok := capability(facts.Capabilities, capSlowDown); ok {
		t.Fatal("one slow-down already blamed the missing token")
	}
	c := NewClient("xoxb-synthetic", fake.Client())
	for range 4 {
		c.slowed("conversations.history")
	}
	hint, ok := capability(view(ws, env).Capabilities, capSlowDown)
	if !ok || hint.FixLabel != "Make it instant" || !strings.Contains(hint.Why, "App-Level Token") || !strings.Contains(hint.FixURL, "step=app_token") {
		t.Fatalf("hint %+v", hint)
	}
	clock.Advance(slowWindow + time.Second)
	if _, ok := capability(view(ws, env).Capabilities, capSlowDown); ok {
		t.Fatal("the hint outlived its ten minutes")
	}
	refreshing.settle()
}

// unreachable is a network on which nothing answers.
type unreachable struct{}

func (unreachable) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("synthetic network failure")
}

func capability(list []pluginapi.Capability, key string) (pluginapi.Capability, bool) {
	for _, c := range list {
		if c.Key == key {
			return c, true
		}
	}
	return pluginapi.Capability{}, false
}

// The plan fixtures: Free, Pro and an app that may not ask yet each give
// the sentences of the capability report.
func TestCapabilityReportPerPlan(t *testing.T) {
	type want struct{ key, state, why, fix string }
	for _, c := range []struct {
		name, answer, app string
		steps             bool
		plan              pluginapi.Plan
		want              []want
	}{
		{"free", `{"ok":true,"plan":"free"}`, "", false, pluginapi.Plan{State: pluginapi.PlanFree, Name: "Free"}, []want{
			{capSave, pluginapi.CapabilityOK, "", ""},
			{capDelete, pluginapi.CapabilityOK, "", ""},
			{capInstant, pluginapi.CapabilityLimited, "ChatKeeper checks every 2 minutes. Add the App-Level Token to make it instant.", "Add it"},
			{capSteps, pluginapi.CapabilityUnavailable, "Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job.", "Open Workflow"},
			{capHistory, pluginapi.CapabilityLimited, "Slack's Free plan hides messages older than 90 days. ChatKeeper can only save what Slack still shows.", ""},
			{capPlan, pluginapi.CapabilityOK, "Your Slack plan: Free", ""},
		}},
		{"paid without the app-level token", `{"ok":true,"plan":"std"}`, "", false, pluginapi.Plan{State: pluginapi.PlanPaid, Name: "Pro"}, []want{
			{capSteps, pluginapi.CapabilityUnavailable, "Workflow Builder steps need the App-Level Token.", "Add it"},
			{capHistory, pluginapi.CapabilityOK, "", ""},
			{capPlan, pluginapi.CapabilityOK, "Your Slack plan: Pro", ""},
		}},
		{"paid with the token, steps not added", `{"ok":true,"plan":"std"}`, "xapp-synthetic", false, pluginapi.Plan{State: pluginapi.PlanPaid, Name: "Pro"}, []want{
			{capInstant, pluginapi.CapabilityUnknown, "ChatKeeper has not confirmed an open live connection to Slack. It checks every 2 minutes.", ""},
			{capSteps, pluginapi.CapabilityLimited, "Your Slack app doesn't have ChatKeeper's steps yet.", "Update the app"},
		}},
		{"paid with the token and steps", `{"ok":true,"plan":"plus"}`, "xapp-synthetic", true, pluginapi.Plan{State: pluginapi.PlanPaid, Name: "Business+"}, []want{
			{capSteps, pluginapi.CapabilityLimited, "Almost ready. Add a ChatKeeper step to a workflow in Slack and run it once; ChatKeeper will confirm here.", "How to add a step"},
		}},
		{"missing scope", `{"ok":false,"error":"missing_scope","needed":"team.billing:read","provided":"channels:read"}`, "", false, pluginapi.Plan{State: pluginapi.PlanUnknown}, []want{
			{capSave, pluginapi.CapabilityOK, "", ""},
			{capSteps, pluginapi.CapabilityUnknown, "ChatKeeper can't see your Slack plan, so it can't tell whether steps will work.", "Update the app"},
			{capPlan, pluginapi.CapabilityUnknown, "ChatKeeper can't see your Slack plan yet.", "Update the app in Slack"},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetSnapshot(t)
			appAsksForPlan(t, true)
			fake := slacktest.New(t)
			bigWorkspace(fake)
			planOf(fake, c.answer)
			ws, env := bigEnv(fake)
			ws.WorkflowSteps = c.steps
			if c.app != "" {
				env.Credentials["app_token"] = c.app
			}
			if c.steps {
				// The person finished the update panel (the card, v2 PR 9).
				if e := (Plugin{}).StepsAdded(context.Background(), ws, env); e != nil {
					t.Fatal(e)
				}
			}
			view(ws, env)
			refreshing.settle()
			facts := view(ws, env)
			if facts.Plan != c.plan {
				t.Fatalf("plan %+v, want %+v", facts.Plan, c.plan)
			}
			for _, w := range c.want {
				got, ok := capability(facts.Capabilities, w.key)
				if !ok || got.State != w.state || got.Why != w.why || got.FixLabel != w.fix {
					t.Errorf("%s: %+v, want %+v", w.key, got, w)
				}
			}
			if c.name == "missing scope" {
				if _, ok := capability(facts.Capabilities, capHistory); ok {
					t.Error("an unknown plan still claimed to know the history limit")
				}
				// The user token was tried after the bot token.
				if n := fake.Calls("team.billing.info"); n != 2 {
					t.Errorf("the plan was asked for %d times, want once per token", n)
				}
			}
			// Capabilities alone never calls Slack.
			before := callsOf(fake)
			Plugin{}.Capabilities(context.Background(), ws, env)
			if got := callsOf(fake); fmt.Sprint(got) != fmt.Sprint(before) {
				t.Errorf("Capabilities called Slack: %v, then %v", before, got)
			}
		})
	}
}

// appAsksForPlan sets whether ChatKeeper's app asks Slack for the plan.
func appAsksForPlan(t *testing.T, asks bool) {
	old := asksForPlan
	asksForPlan = func() bool { return asks }
	t.Cleanup(func() { asksForPlan = old })
}

// An app that does not ask for the plan cannot be told to fix it: nothing is
// said about the plan, and the steps depend on the token and the app alone.
func TestUnknownPlanIsSilentWhileTheAppDoesNotAskForIt(t *testing.T) {
	resetSnapshot(t)
	appAsksForPlan(t, false)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	planOf(fake, `{"ok":false,"error":"missing_scope"}`)
	ws, env := bigEnv(fake)
	view(ws, env)
	refreshing.settle()
	list := view(ws, env).Capabilities
	if _, ok := capability(list, capPlan); ok {
		t.Fatalf("the plan is named: %+v", list)
	}
	if steps, _ := capability(list, capSteps); steps.State != pluginapi.CapabilityUnavailable || steps.Why != "Workflow Builder steps need the App-Level Token." {
		t.Fatalf("%+v", steps)
	}
	// A plan Slack does tell us is still used.
	planOf(fake, `{"ok":true,"plan":"free"}`)
	if e := (Plugin{}).Refresh(context.Background(), ws, env, pluginapi.FactPlan); e != nil {
		t.Fatal(e)
	}
	if steps, _ := capability(view(ws, env).Capabilities, capSteps); !strings.Contains(steps.Why, "need a paid Slack plan") {
		t.Fatalf("%+v", steps)
	}
}

// The token sentences: a rejected bot token, no user token, a member's
// token, and a user token Slack refuses.
func TestCapabilityReportPerToken(t *testing.T) {
	for _, c := range []struct {
		name               string
		arrange            func(*slacktest.Server, pluginapi.Env)
		key, state, why    string
		fixLabel, fixParts string
	}{
		{"bot token rejected", func(f *slacktest.Server, _ pluginapi.Env) {
			f.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"token_revoked"}`) }
		}, capSave, pluginapi.CapabilityUnavailable, "Slack no longer accepts ChatKeeper's token.", "Paste a new token", "/settings/connect?workspace=fixture"},
		{"no user token", func(_ *slacktest.Server, env pluginapi.Env) { delete(env.Credentials, "cleanup_token") },
			capDelete, pluginapi.CapabilityUnavailable, "ChatKeeper can save threads but can't delete them: the User OAuth Token is missing.", "Paste it", "/settings/connect?workspace=fixture"},
		{"not an admin", func(f *slacktest.Server, _ pluginapi.Env) {
			f.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"ok":true,"user":{"id":"UOWNER","name":"ana"}}`)
			}
		}, capDelete, pluginapi.CapabilityLimited, "You're not a Slack admin, so Slack only lets ChatKeeper delete your own messages. Threads with other people's messages are saved and stay in Slack.", "Ask an admin", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetSnapshot(t)
			fake := slacktest.New(t)
			bigWorkspace(fake)
			ws, env := bigEnv(fake)
			c.arrange(fake, env)
			view(ws, env)
			refreshing.settle()
			got, ok := capability(view(ws, env).Capabilities, c.key)
			if !ok || got.State != c.state || got.Why != c.why || got.FixLabel != c.fixLabel || got.FixURL != c.fixParts {
				t.Fatalf("%+v", got)
			}
		})
	}
	// While a workspace is being set up there is no page to send a fix to.
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	ws, env := bigEnv(fake)
	ws.ID = "~setup:synthetic"
	delete(env.Credentials, "cleanup_token")
	view(ws, env)
	refreshing.settle()
	for _, c := range view(ws, env).Capabilities {
		if c.FixURL != "" {
			t.Errorf("%s links to %q during setup", c.Key, c.FixURL)
		}
	}
}

// A record never outlives its token; a failed refresh keeps the last good
// value, says what went wrong and is tried again a minute later, not on
// every poll; a person's Refresh runs at once.
func TestRecordsFollowTheTokenAndSurviveFailures(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	clock := newTestClock(t)
	ws, env := bigEnv(fake)
	view(ws, env)
	refreshing.settle()

	// Another bot token: nothing read with the first one is shown.
	other := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic-other"}, HTTP: &http.Client{Transport: unreachable{}}, Facts: env.Facts}
	ended, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	if facts := (Plugin{}).Facts(ended, ws, other); len(facts.People)+len(facts.Channels)+len(facts.Emoji) != 0 || len(facts.FetchedAt) != 0 {
		t.Fatalf("another token saw %d people", len(facts.People))
	}
	refreshing.settle()
	view(ws, env)
	refreshing.settle()

	// The member list fails from now on.
	fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }
	clock.Advance(keptFor[pluginapi.FactPeople] + time.Second)
	before := fake.Calls("users.list")
	for range 5 {
		view(ws, env)
		refreshing.settle()
		clock.Advance(5 * time.Second)
	}
	facts := view(ws, env)
	if n := fake.Calls("users.list") - before; n != 1 {
		t.Fatalf("a failing list was asked for %d times in 25 seconds", n)
	}
	if len(facts.People) != bigMembers || facts.Problems[pluginapi.FactPeople] == "" || facts.FetchedAt[pluginapi.FactPeople].IsZero() {
		t.Fatalf("after a failure: %d people, problem %q", len(facts.People), facts.Problems[pluginapi.FactPeople])
	}
	if strings.Contains(facts.Problems[pluginapi.FactPeople], "xoxb-") {
		t.Fatal("a problem shows a token")
	}
	clock.Advance(retryAfter)
	view(ws, env)
	refreshing.settle()
	if n := fake.Calls("users.list") - before; n != 2 {
		t.Fatalf("no retry after a minute (%d calls)", n)
	}

	// Refresh list: a person asked, so it runs now and reports the failure;
	// once Slack answers again the problem is gone.
	if e := (Plugin{}).Refresh(context.Background(), ws, env, pluginapi.FactPeople); e == nil {
		t.Fatal("a failed refresh reported no error")
	}
	bigWorkspace(fake)
	if e := (Plugin{}).Refresh(context.Background(), ws, env, pluginapi.FactPeople); e != nil {
		t.Fatal(e)
	}
	if facts = view(ws, env); facts.Problems[pluginapi.FactPeople] != "" || !facts.FetchedAt[pluginapi.FactPeople].Equal(clock.Now()) {
		t.Fatalf("after a good refresh: %+v at %v", facts.Problems, facts.FetchedAt[pluginapi.FactPeople])
	}
	if e := (Plugin{}).Refresh(context.Background(), ws, pluginapi.Env{HTTP: env.HTTP, Facts: env.Facts}, pluginapi.FactPeople); e == nil {
		t.Fatal("a refresh without a token did not say so")
	}
	refreshing.settle()
}

// Home's check answers from the snapshot: which channels the bot left, and
// what the user token may delete, with no call per look.
func TestHealthAndDeleteAccessComeFromTheSnapshot(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	fake.Overrides["conversations.info"] = func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("channel")
		fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"name":"family","is_member":%t}}`, id, id != "CFIXTURE0002")
	}
	ws, env := bigEnv(fake)
	ctx := context.Background()
	health := Plugin{}.ProbeHealth(ctx, ws, env)
	if health.Rejected || len(health.Missing) != 1 || health.Missing[0].ID != "CFIXTURE0002" || health.Missing[0].Name != "family" {
		t.Fatalf("%+v", health)
	}
	access := Plugin{}.DeleteAccess(ctx, ws, env, env.Credentials["cleanup_token"])
	if access.Level != "all" || access.Who.UserID != "UOWNER" {
		t.Fatalf("%+v", access)
	}
	refreshing.settle()
	before := callsOf(fake)
	for range 50 {
		Plugin{}.ProbeHealth(ctx, ws, env)
		Plugin{}.DeleteAccess(ctx, ws, env, env.Credentials["cleanup_token"])
	}
	refreshing.settle()
	if got := callsOf(fake); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Fatalf("looking again called Slack: %v, then %v", before, got)
	}
	// Without a store (setup, a pasted token) the check is made now.
	live := pluginapi.Env{Credentials: env.Credentials, HTTP: env.HTTP}
	if got := (Plugin{}).ProbeHealth(ctx, ws, live); len(got.Missing) != 1 || fake.Calls("conversations.info") == before["conversations.info"] {
		t.Fatalf("live check: %+v", got)
	}
	if got := (Plugin{}).DeleteAccess(ctx, ws, env, "xoxp-synthetic-pasted"); got.Level == "" {
		t.Fatalf("a pasted token was not checked now: %+v", got)
	}
	if got := (Plugin{}).DeleteAccess(ctx, ws, env, ""); got.Level != "none" {
		t.Fatalf("%+v", got)
	}
}

// What can break at any moment is noticed within the minute while a page
// is open: a bot token Slack stops accepting, a user token it stops
// accepting, a channel the bot was removed from. The cost stays bounded:
// the more channels there are to ask about, the longer the answer is kept.
func TestBrokenTokensAndChannelsAreNoticedSoon(t *testing.T) {
	resetSnapshot(t)
	fake := slacktest.New(t)
	bigWorkspace(fake)
	fake.Overrides["conversations.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"name":"family","is_member":true}}`, r.URL.Query().Get("channel"))
	}
	clock := newTestClock(t)
	ws, env := bigEnv(fake)
	ctx := context.Background()
	look := func() (pluginapi.Health, pluginapi.DeleteAccess, []pluginapi.Capability) {
		view(ws, env)
		refreshing.settle()
		return Plugin{}.ProbeHealth(ctx, ws, env), Plugin{}.DeleteAccess(ctx, ws, env, env.Credentials["cleanup_token"]), Plugin{}.Capabilities(ctx, ws, env)
	}
	if h, access, _ := look(); h.Rejected || len(h.Missing) != 0 || access.Level != "all" {
		t.Fatalf("%+v %+v", h, access)
	}

	// The user token is revoked.
	working := fake.Overrides["auth.test"]
	fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "xoxp-") {
			fmt.Fprint(w, `{"ok":false,"error":"token_revoked"}`)
			return
		}
		working(w, r)
	}
	if _, access, _ := look(); access.Level != "all" {
		t.Fatal("the record was read again before its time")
	}
	clock.Advance(healthSoonest)
	_, access, list := look()
	if c, _ := capability(list, capDelete); access.Level != "none" || c.State != pluginapi.CapabilityUnavailable || c.Why != "ChatKeeper can save threads but can't delete them: Slack doesn't accept the User OAuth Token." || c.FixLabel != "Paste a new token" {
		t.Fatalf("%+v %+v", access, c)
	}

	// The bot leaves a channel.
	fake.Overrides["auth.test"] = working
	fake.Overrides["conversations.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":false,"error":"not_in_channel"}`)
	}
	clock.Advance(healthSoonest)
	if h, access, _ := look(); len(h.Missing) != 2 || access.Level != "all" {
		t.Fatalf("%+v %+v", h, access)
	}

	// The bot token is revoked, and capture is the first to hear it: the
	// very next look knows, without waiting for the record's time.
	fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"invalid_auth"}`) }
	clock.Advance(time.Second)
	if h, _, _ := look(); h.Rejected {
		t.Fatal("known before anything was asked")
	}
	fake.Overrides["conversations.history"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"invalid_auth"}`) }
	if _, e := NewClient("xoxb-synthetic", fake.Client()).Call(ctx, "conversations.history", nil); e == nil {
		t.Fatal("the fixture accepted a revoked token")
	}
	h, _, list := look()
	if c, _ := capability(list, capSave); !h.Rejected || c.State != pluginapi.CapabilityUnavailable || c.Why != "Slack no longer accepts ChatKeeper's token." || len(list) != 1 {
		t.Fatalf("%+v %+v", h, list)
	}
	// Knowing it does not mean asking on every look.
	before := fake.Calls("auth.test")
	for range 10 {
		look()
	}
	if n := fake.Calls("auth.test") - before; n != 0 {
		t.Fatalf("%d more checks of a token already known to be refused", n)
	}

	// The time an answer is kept grows with what it costs to ask.
	for channels, want := range map[int]time.Duration{0: 20 * time.Second, 1: 20 * time.Second, 3: 20 * time.Second, 5: 30 * time.Second, 12: 72 * time.Second, 20: 2 * time.Minute, 200: 2 * time.Minute} {
		w := pluginapi.Workspace{ID: "fixture", Channels: make([]string, channels)}
		if got := snapshotOf(w, env).kept(pluginapi.FactHealth); got != want {
			t.Errorf("%d channels: kept %v, want %v", channels, got, want)
		}
	}
	if got := snapshotOf(pluginapi.Workspace{ID: "fixture", AutoChannels: true}, env).kept(pluginapi.FactHealth); got != healthSoonest {
		t.Errorf("automatic channels: kept %v", got)
	}
	if got := snapshotOf(ws, env).kept(pluginapi.FactPeople); got != time.Hour {
		t.Errorf("people: kept %v", got)
	}
}
