package slack_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// grant makes the fake's bot token carry exactly these scopes.
func grant(f *slacktest.Server, bot string) {
	f.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xoxp-") {
			w.Header().Set("X-OAuth-Scopes", "chat:write,users:read,channels:history,groups:history")
			fmt.Fprint(w, `{"ok":true,"team":"Fixture","team_id":"TFIXTURE","user_id":"UOWNER"}`)
			return
		}
		w.Header().Set("X-OAuth-Scopes", bot)
		fmt.Fprint(w, `{"ok":true,"team":"Fixture","team_id":"TFIXTURE","user_id":"UBOT","bot_id":"BFIXTURE"}`)
	}
}

const everyBotScope = "channels:join,channels:history,channels:read,groups:history,groups:read,reactions:read,files:read,users:read,emoji:read,chat:write,reactions:write"

// The three tokens carry Slack's names, in the order Slack's OAuth Tokens
// box shows them, and no older name for them is left.
func TestTokenFieldsCarrySlacksNames(t *testing.T) {
	slots := step(t, "connect").CredentialSlots
	var got []string
	for _, s := range slots {
		got = append(got, s.Key+"="+s.Label)
		if s.Why == "" || s.LinkURL == "" {
			t.Errorf("%s has no reason or link", s.Label)
		}
		for _, old := range []string{"cleanup", "your token", "chatkeeper's token", "instant mode", "xapp", "xoxp", "xoxb"} {
			if strings.Contains(strings.ToLower(s.Label+" "+s.Why), old) {
				t.Errorf("%q still says %q", s.Label+": "+s.Why, old)
			}
		}
	}
	want := []string{"cleanup_token=User OAuth Token", "bot_token=Bot User OAuth Token", "app_token=App-Level Token"}
	if !slices.Equal(got, want) {
		t.Fatalf("fields %v, want %v", got, want)
	}
	if !slots[1].Required || slots[0].Required || !slots[2].Optional {
		t.Fatal("only the Bot User OAuth Token is required; only the App-Level Token is optional")
	}
}

// A token is copied from its own page of this app only where that page was
// opened on a real workspace. The pages of live gate G3 are off until it
// passes: their links open the list of apps.
func TestSlotLinksOpenTheAppsOwnPages(t *testing.T) {
	links := slack.SlotLinks("TFIXTURE", "AFIXTURE")
	const base = "https://app.slack.com/app-settings/TFIXTURE/AFIXTURE/"
	if links["cleanup_token"] != slack.AppsURL || links["bot_token"] != slack.AppsURL || links["app_token"] != base+"general" {
		t.Fatal("an unverified page is linked by default", links)
	}
	for k, l := range slack.SlotLinks("", "") {
		if l != slack.AppsURL {
			t.Errorf("%s links to %s before the app is known", k, l)
		}
	}
	// Behind the gate the per-app page is still there.
	defer slack.DeepPage("oauth", true)()
	if got := slack.SlotLinks("TFIXTURE", "AFIXTURE"); got["bot_token"] != base+"oauth" || got["cleanup_token"] != base+"oauth" || got["app_token"] != base+"general" {
		t.Fatal("gate on", got)
	}
}

// A test of one token answers in plain words, with the pages to copy from.
func TestOneTokenTestSaysWhoseItIs(t *testing.T) {
	f := slacktest.New(t)
	grant(f, everyBotScope)
	f.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"user":{"id":"UOWNER","name":"fixture","real_name":"Ana Fixture","is_admin":false}}`)
	}
	env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic-names", "cleanup_token": "xoxp-synthetic-names"}, HTTP: f.Client()}
	test := func(key string, env pluginapi.Env) pluginapi.StepResult {
		t.Helper()
		res, err := step(t, "connect").Test(context.Background(), nil, []byte(`{"credential_key":"`+key+`"}`), env)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	bot := test("bot_token", env)
	if !bot.OK || !strings.Contains(string(bot.Data), `"identity":"ChatKeeper in Fixture"`) || !strings.Contains(string(bot.Data), `"bot_token":"https://api.slack.com/apps"`) || !strings.Contains(string(bot.Data), `"app_token":"https://app.slack.com/app-settings/TFIXTURE/AFIXTURE/general"`) {
		t.Fatal(bot.OK, string(bot.Data))
	}
	user := test("cleanup_token", env)
	if !user.OK || !strings.Contains(string(user.Data), `"identity":"You (Ana Fixture) · not an admin"`) || !strings.Contains(string(user.Data), "You're not a Slack admin, so Slack only lets ChatKeeper delete your own messages.") {
		t.Fatal(user.OK, string(user.Data))
	}
	// With no token a field says what is missing, without asking Slack.
	before := f.Calls("auth.test")
	none := pluginapi.Env{Credentials: pluginapi.Credentials{}, HTTP: f.Client()}
	if got := test("cleanup_token", none); got.OK || got.Messages[0] != "ChatKeeper can save threads but can't delete them: the User OAuth Token is missing." {
		t.Fatal(got)
	}
	if got := test("app_token", none); got.OK || got.Messages[0] != "ChatKeeper checks every 2 minutes. Add the App-Level Token to make it instant." {
		t.Fatal(got)
	}
	if f.Calls("auth.test") != before {
		t.Fatal("an empty field asked Slack")
	}
	// A refused token says so, and is marked for pasting again.
	f.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":false,"error":"token_revoked"}`) }
	if got := test("bot_token", env); got.OK || !strings.Contains(string(got.Data), `"refused":true`) || !strings.Contains(got.Messages[0], "Slack didn't accept this token") || strings.Contains(got.Messages[0], "token_revoked") {
		t.Fatal(got.Messages, string(got.Data))
	}
}

// The update panel lists exactly what the app lacks and nothing else.
func TestAppUpdateListsOnlyWhatIsMissing(t *testing.T) {
	f := slacktest.New(t)
	ws := pluginapi.Workspace{Settings: pluginapi.Settings(`{"team_id":"TFIXTURE","app_id":"AFIXTURE"}`)}
	seeded := map[string]bool{}
	update := func(token, scopes string, want ...string) pluginapi.AppUpdate {
		grant(f, scopes)
		env := pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": token}, HTTP: f.Client()}
		if !seeded[token] {
			if err := (slack.Plugin{}).Refresh(context.Background(), ws, env, pluginapi.FactIdentity); err != nil {
				t.Fatal(err)
			}
			seeded[token] = true
		}
		return (slack.Plugin{}).AppUpdate(context.Background(), ws, env, want)
	}
	defer slack.AskPlanScope(true)()
	// missing_scope: an app made before ChatKeeper read the plan.
	got := update("xoxb-synthetic-old-app", everyBotScope, pluginapi.WantPlan)
	if want := []string{"# Under oauth_config → scopes → bot, add:", "      - " + slack.PlanScope}; !slices.Equal(got.Lines, want) {
		t.Fatalf("lines %q, want %q", got.Lines, want)
	}
	// Live gate G3: until these two pages are seen to open, the list of apps.
	if got.EditURL != slack.AppsURL || got.InstallURL != slack.AppsURL {
		t.Fatal("an unverified page is linked by default", got.EditURL, got.InstallURL)
	}
	func() {
		defer slack.DeepPage("app-manifest", true)()
		defer slack.DeepPage("install-on-team", true)()
		on := update("xoxb-synthetic-old-app", everyBotScope, pluginapi.WantPlan)
		if on.EditURL != "https://app.slack.com/app-settings/TFIXTURE/AFIXTURE/app-manifest" || on.InstallURL != "https://app.slack.com/app-settings/TFIXTURE/AFIXTURE/install-on-team" {
			t.Fatal("gate on", on.EditURL, on.InstallURL)
		}
	}()
	if !strings.Contains(got.FullManifest, "      - "+slack.PlanScope+"\n") || !strings.Contains(got.FullManifest, "display_information:") {
		t.Fatal("the full manifest does not carry the scope")
	}
	// Nothing missing: nothing to do.
	if got := update("xoxb-synthetic-new-app", everyBotScope+","+slack.PlanScope, pluginapi.WantPlan); len(got.Lines) != 0 {
		t.Fatalf("a complete app is asked for %q", got.Lines)
	}
	// Without asking for the plan, the plan scope is not wanted.
	if got := update("xoxb-synthetic-old-app", everyBotScope); len(got.Lines) != 0 {
		t.Fatalf("%q", got.Lines)
	}
	// Until ChatKeeper's own manifest asks for it, neither is it with the plan.
	slack.AskPlanScope(false)
	if got := update("xoxb-synthetic-old-app", everyBotScope, pluginapi.WantPlan); len(got.Lines) != 0 {
		t.Fatalf("a new app is told to add %q", got.Lines)
	}
	// Scopes of both tokens, each under its own heading.
	got = update("xoxb-synthetic-older-app", strings.ReplaceAll(everyBotScope, ",reactions:write", ""))
	if want := []string{"# Under oauth_config → scopes → bot, add:", "      - reactions:write"}; !slices.Equal(got.Lines, want) {
		t.Fatalf("lines %q", got.Lines)
	}
	// Workflow Builder: the lines that carry the steps.
	steps := strings.Join(update("xoxb-synthetic-new-app", everyBotScope, pluginapi.WantSteps).Lines, "\n")
	for _, want := range []string{"      - function_executed", "  org_deploy_enabled: true", "  function_runtime: remote", "  interactivity:", "functions:", "# At the end, add:"} {
		if !strings.Contains(steps, want) {
			t.Errorf("steps lines lack %q:\n%s", want, steps)
		}
	}
	if strings.Contains(steps, "channels:history") || strings.Contains(steps, "display_information") {
		t.Fatalf("steps lines repeat what the app has:\n%s", steps)
	}
	// What a token test learned is kept: a second panel asks Slack nothing.
	before := f.Calls("auth.test")
	update("xoxb-synthetic-new-app", everyBotScope, pluginapi.WantSteps)
	if f.Calls("auth.test") != before {
		t.Fatal("showing the panel again asked Slack")
	}
}
