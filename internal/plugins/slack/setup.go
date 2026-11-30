package slack

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"

	"io"
	"net/http"
	"net/url"

	"sort"
	"strings"
)

const createBody = `Create the ChatKeeper app in Slack, then paste the tokens Slack gives you.`

// createTrouble is shown collapsed under "Having trouble?" on the connect screen.
const createTrouble = `Where are the tokens? In Slack, open OAuth & Permissions. Under OAuth Tokens, click Copy next to each token and paste it here, in any field and in any order.
Slack shows Request to install? Your workspace needs an admin to approve new apps. This page keeps your place; come back when it is approved.
Slack shows a different screen? Choose From a manifest, pick your workspace, switch to YAML and paste the text below.`

// Slack has no API that creates app-level tokens (apps.manifest.create returns
// only the app id and OAuth credentials), so this step guides the user through
// the one manual page and then verifies the result. Backticked values that match
// a Copy entry render inline with a copy button.
const appTokenBody = `Optional, recommended: with an App-Level Token ChatKeeper saves a thread the moment someone reacts, on any message. Without it ChatKeeper checks every two minutes and only sees reactions on the first message of a thread.

Slack has no way to make this token for you, so it takes one minute by hand:
1. Click Open Basic Information below, scroll down to App-Level Tokens and click Generate Token and Scopes.
2. Token Name: ` + "`chatkeeper`" + `
3. Click Add Scope and choose ` + "`connections:write`" + ` (the only one it needs).
4. Click Generate, then Copy the token (it starts with xapp-) and click Done.
5. Paste it below. It is checked as soon as you paste.`

const appTokenUpgrade = "Make it instant"

// appTokenNeed is the one line shown while no app token is saved. Simple
// screens never say "workflow", so the steps are called automation steps.
const appTokenNeed = "Automation steps and instant capture need the app token (xapp-)."

// appTokenFix labels the link to the paste box.
const appTokenFix = "Paste app token"

func (Plugin) SetupFlow() []pluginapi.SetupStep {
	return []pluginapi.SetupStep{
		{ID: "connect", Title: "Connect Slack", Kind: "form", Body: createBody, Trouble: createTrouble,
			Links:           []pluginapi.Link{{Label: "Create Slack app", URL: CreateAppURL(), Help: HelpCreateApp}},
			Copy:            []pluginapi.CopyText{{Label: "App manifest (YAML)", Value: AppManifest}},
			Help:            []string{slotHelp("cleanup_token"), slotHelp("bot_token"), slotHelp("app_token")},
			CredentialSlots: connectSlots(),
			Schema:          json.RawMessage(`{"type":"object","properties":{"bot_token":{"type":"string","title":"Bot User OAuth Token","x-secret":true},"cleanup_token":{"type":"string","title":"User OAuth Token","x-secret":true}},"required":["bot_token"]}`),
			Run:             validateConnect, Test: validateConnect},
		{ID: "app_token", Deferred: true, Title: "Add the app-level token", Kind: "form", Body: appTokenBody, Copy: []pluginapi.CopyText{{Label: "Token Name", Value: AppTokenName}, {Label: "Scope", Value: AppTokenScope}}, Schema: json.RawMessage(`{"type":"object","properties":{"app_token":{"type":"string","title":"App-Level Token (xapp-)","x-secret":true,"x-help":"app_token"}}}`), Help: []string{HelpAppToken, HelpSocketMode}, Prepare: appTokenLinks, Run: validateApp, Test: validateApp, Skip: "Continue with polling only", SkipNote: "Polling only: ChatKeeper checks for reactions on the first message of each thread every two minutes; reactions on replies need live events. Use Make it instant on the dashboard to add an app-level token later.", Upgrade: appTokenUpgrade, UpgradeNeed: appTokenNeed, UpgradeFix: appTokenFix},
		{ID: "channels", Title: "Choose channels", Kind: "choose", Body: "Choose All invited channels, or a channel below. Private channels appear after inviting the bot. If a channel says invite the bot, open that channel and type /invite @ChatKeeper, then refresh this page.", Schema: json.RawMessage(`{"type":"object","properties":{"channels":{"type":"array","title":"Channels","items":{"type":"string"},"x-widget":"channel-picker","x-help":"invite_bot"}}}`), Help: []string{HelpInviteBot}, Run: setupChannels, Prepare: func(ctx context.Context, st pluginapi.SetupState, env pluginapi.Env) (pluginapi.StepResult, error) {
			return setupChannels(ctx, st, nil, env)
		}},
		{ID: "trigger", Title: "Choose reactions", Kind: "form", Body: "Pick one or more reactions. With live events (Socket Mode), adding one to any message in a thread, the first message or a reply, archives the whole thread instantly. Polling only reads reactions on the first message of each thread, so without an app-level token react on the first message. Skin tones count: :+1: matches every tone; type a toned name such as +1::skin-tone-3 to require that tone.", Schema: json.RawMessage(`{"type":"object","properties":{"reactions":{"type":"array","title":"Trigger reactions","items":{"type":"string"},"default":["file_cabinet"],"x-widget":"reaction-picker"},"match":{"type":"string","title":"Archive when","enum":["any","all"],"default":"any"}},"required":["reactions"]}`), Prepare: reactionChoices, Run: setupTrigger},
		{ID: "ready", Title: "Connection ready", Kind: "instructions", Body: "Your connection is ready. Next choose where to save your archived threads."},
	}
}

func authTest(ctx context.Context, c *Client, token string) (map[string]any, map[string]bool, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://slack.com/api/auth.test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, e := c.http.Do(req)
	if e != nil {
		return nil, nil, errAPI
	}
	defer res.Body.Close()
	b, e := io.ReadAll(io.LimitReader(res.Body, maxJSON+1))
	if e != nil || len(b) > int(maxJSON) || res.StatusCode != 200 {
		return nil, nil, errAPI
	}
	doc, e := parse(b)
	if e != nil {
		return nil, nil, e
	}
	granted := map[string]bool{}
	for _, s := range strings.Split(res.Header.Get("X-OAuth-Scopes"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			granted[s] = true
		}
	}
	return doc, granted, nil
}

// botInfo is what the bot token says about itself. fail is "" when Slack
// accepted it: "format", "refused" (with Slack's code), "network" or
// "identity" otherwise. missing lists required scopes it was not granted.
type botInfo struct {
	team, teamID, user, userID, appID string
	granted                           map[string]bool
	missing                           []string
	fail, code                        string
}

// inspectBot asks Slack who the bot token is: auth.test, then bots.info for
// the app. It remembers what it learned for the update panel.
func inspectBot(ctx context.Context, env pluginapi.Env) botInfo {
	token := env.Credentials["bot_token"]
	if !validToken(token, "xoxb-") {
		return botInfo{fail: "format"}
	}
	c := NewClient(token, env.HTTP)
	doc, granted, e := authTest(ctx, c, token)
	if e != nil {
		var api apiError
		if errors.As(e, &api) {
			forgetScopes(token)
			return botInfo{fail: "refused", code: api.code}
		}
		return botInfo{fail: "network"}
	}
	if !id(doc["team_id"], "team") || !id(doc["user_id"], "user") {
		return botInfo{fail: "identity"}
	}
	b := botInfo{team: str(doc["team"]), teamID: str(doc["team_id"]), user: str(doc["user"]), userID: str(doc["user_id"]), granted: granted}
	if bot := str(doc["bot_id"]); bot != "" {
		if info, e := c.Call(ctx, "bots.info", url.Values{"bot": {bot}}); e == nil {
			if v, ok := info["bot"].(map[string]any); ok && appPattern.MatchString(str(v["app_id"])) {
				b.appID = str(v["app_id"])
			}
		}
	}
	for _, s := range requiredScopes {
		if !granted[s] {
			b.missing = append(b.missing, s)
		}
	}
	rememberScopes(token, tokenFacts{scopes: granted, team: b.teamID, app: b.appID})
	return b
}

// validateBot is both the Test connection action and the Continue check.
func validateBot(ctx context.Context, _ pluginapi.SetupState, _ json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
	b := inspectBot(ctx, env)
	switch b.fail {
	case "format":
		return pluginapi.StepResult{FieldErrors: map[string]string{"bot_token": "Paste the Bot User OAuth Token starting with xoxb-"}}, nil
	case "refused":
		return pluginapi.StepResult{Messages: []string{"Bot token is invalid (" + b.code + "). Copy the Bot User OAuth Token from Install App or OAuth & Permissions."}, Checks: []pluginapi.Check{{Label: "Bot token", Detail: "rejected by Slack: " + b.code}}}, nil
	case "network":
		return pluginapi.StepResult{Messages: []string{"Could not connect to Slack. Check your network and try again."}, Checks: []pluginapi.Check{{Label: "Slack API", Detail: "unreachable"}}}, nil
	case "identity":
		return pluginapi.StepResult{Messages: []string{"Bot token is invalid. Copy the Bot User OAuth Token from Install App or OAuth & Permissions."}}, nil
	}
	checks := []pluginapi.Check{
		{Label: "Workspace", Detail: strings.TrimSpace(b.team + " (" + b.teamID + ")"), OK: true},
		{Label: "Bot user", Detail: strings.TrimSpace("@" + b.user + " (" + b.userID + ")"), OK: true},
	}
	if b.appID != "" {
		checks = append(checks, pluginapi.Check{Label: "Slack app", Detail: b.appID, OK: true})
	}
	for _, s := range requiredScopes {
		checks = append(checks, pluginapi.Check{Label: "Scope " + s, Detail: grantedText(b.granted[s]), OK: b.granted[s]})
	}
	optional := []string{}
	for s := range optionalScopes {
		optional = append(optional, s)
	}
	sort.Strings(optional)
	for _, s := range optional {
		detail := grantedText(b.granted[s]) + " (optional: " + optionalScopes[s] + ")"
		checks = append(checks, pluginapi.Check{Label: "Scope " + s, Detail: detail, OK: b.granted[s], Optional: true})
	}
	if len(b.missing) > 0 {
		return pluginapi.StepResult{Checks: checks, Messages: []string{"Missing scopes: " + strings.Join(b.missing, ", ") + ". Add these bot permissions in OAuth & Permissions, then reinstall the app."}}, nil
	}
	data := map[string]any{"team_id": b.teamID, "team_name": b.team}
	if b.appID != "" {
		data["app_id"] = b.appID
	}
	raw, _ := json.Marshal(data)
	return pluginapi.StepResult{OK: true, Data: raw, Checks: checks, Messages: []string{"✓ Bot User OAuth Token · " + botIdentity(b)}}, nil
}

func grantedText(ok bool) string {
	if ok {
		return "granted"
	}
	return "missing"
}

func appTokenLinks(ctx context.Context, st pluginapi.SetupState, env pluginapi.Env) (pluginapi.StepResult, error) {
	teamID, appID := expectedApp(ctx, st, env)
	res := pluginapi.StepResult{OK: true, Links: AppLinks(teamID, appID)}
	if res.Links[0].URL == AppsURL {
		res.Messages = []string{"ChatKeeper could not look up your app from the bot token. Open your Slack apps, pick the ChatKeeper app, then open Basic Information."}
	}
	return res, nil
}

// validateApp opens a real Socket Mode connection, waits for Slack's hello and
// confirms the token belongs to the bot token's app.
func validateApp(ctx context.Context, st pluginapi.SetupState, _ json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
	token := env.Credentials["app_token"]
	if token == "" {
		return pluginapi.StepResult{FieldErrors: map[string]string{"app_token": "Paste the App-Level Token starting with xapp-, or choose Continue with polling only"}}, nil
	}
	if strings.HasPrefix(token, "xoxb-") || strings.HasPrefix(token, "xoxp-") || strings.HasPrefix(token, "xoxe") {
		return pluginapi.StepResult{FieldErrors: map[string]string{"app_token": "That is not an app-level token. Generate one under Basic Information > App-Level Tokens; it starts with xapp- (the xoxb- bot token goes in the previous step)"}}, nil
	}
	if !validToken(token, "xapp-") {
		return pluginapi.StepResult{FieldErrors: map[string]string{"app_token": "Paste the App-Level Token starting with xapp-, without spaces"}}, nil
	}
	team, want, why := verifiedApp(ctx, st, env)
	links := AppLinks(team, want)
	check, got, ok := socketHandshake(ctx, NewClient("", env.HTTP), token)
	if !ok {
		return pluginapi.StepResult{Checks: []pluginapi.Check{check}, Links: links, Messages: []string{"Socket Mode test failed: " + check.Detail}}, nil
	}
	checks := []pluginapi.Check{{Label: "App-level token", Detail: "accepted (" + AppTokenScope + ")", OK: true}, check}
	// Fail closed: instant capture is only claimed once both sides of the
	// comparison are known, so an unrelated app's token can never pass.
	switch {
	case want == "":
		checks = append(checks, pluginapi.Check{Label: "Same Slack app", Detail: "bot token's app unknown: " + why})
		return pluginapi.StepResult{Checks: checks, Links: links, Messages: []string{"ChatKeeper could not confirm which Slack app the bot token belongs to (" + why + "), so it cannot check that this app-level token is for the same app. Test the bot token again (it needs users:read for bots.info), check your network, then test this token again."}}, nil
	case got == "":
		checks = append(checks, pluginapi.Check{Label: "Same Slack app", Detail: "Slack's hello did not name the app"})
		return pluginapi.StepResult{Checks: checks, Links: links, Messages: []string{"Socket Mode connected, but Slack did not say which app the token belongs to, so ChatKeeper cannot confirm it matches your bot token (" + want + "). Test again; if it persists, generate a new token under Basic Information > App-Level Tokens for " + want + "."}}, nil
	case got != want:
		checks = append(checks, pluginapi.Check{Label: "Same Slack app", Detail: "token is for " + got + ", bot token is for " + want})
		return pluginapi.StepResult{Checks: checks, Links: links, Messages: []string{"This app-level token belongs to a different Slack app (" + got + ") than your bot token (" + want + "). Click Open Basic Information to generate one for " + want + ", then paste it here."}}, nil
	}
	checks = append(checks, pluginapi.Check{Label: "Same Slack app", Detail: got, OK: true})
	return pluginapi.StepResult{OK: true, Checks: checks, Messages: []string{"Socket Mode connected. Reactions will be archived instantly."}}, nil
}

func setupTrigger(_ context.Context, _ pluginapi.SetupState, in json.RawMessage, _ pluginapi.Env) (pluginapi.StepResult, error) {
	var v struct {
		Reactions []string `json:"reactions"`
		Match     string   `json:"match"`
	}
	if json.Unmarshal(in, &v) != nil {
		return pluginapi.StepResult{FieldErrors: map[string]string{"reactions": "Choose at least one reaction"}}, nil
	}
	names := ReactionNames(v.Reactions)
	if len(names) == 0 || len(names) > 20 {
		return pluginapi.StepResult{FieldErrors: map[string]string{"reactions": "Choose between one and 20 reactions"}}, nil
	}
	for _, n := range names {
		if !reactionPattern.MatchString(n) {
			return pluginapi.StepResult{FieldErrors: map[string]string{"reactions": "Use emoji names without colons, for example white_check_mark"}}, nil
		}
	}
	if v.Match != "all" {
		v.Match = "any"
	}
	b, _ := json.Marshal(map[string]any{"trigger": map[string]any{"reactions": names, "who": "any", "match": v.Match}})
	return pluginapi.StepResult{OK: true, Data: b}, nil
}
func setupChannels(ctx context.Context, _ pluginapi.SetupState, in json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
	c := NewClient(env.Credentials["bot_token"], env.HTTP)
	all := map[string]pluginapi.Choice{}
	members := map[string]bool{}
	for _, method := range []string{"users.conversations", "conversations.list"} {
		cursor := ""
		seen := map[string]bool{}
		for pages := 0; pages < 1000; pages++ {
			doc, e := c.Call(ctx, method, url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"200"}, "cursor": {cursor}})
			if e != nil {
				return pluginapi.StepResult{}, errAPI
			}
			chs, ok := doc["channels"].([]any)
			if !ok {
				return pluginapi.StepResult{}, errAPI
			}
			for _, raw := range chs {
				ch, ok := raw.(map[string]any)
				if !ok || !id(ch["id"], "channel") || ch["is_archived"] == true {
					continue
				}
				cid := str(ch["id"])
				if method == "users.conversations" || ch["is_member"] == true {
					members[cid] = true
				}
				label := "#" + str(ch["name"])
				if !members[cid] {
					if ch["is_private"] == true {
						label += " — /invite @ChatKeeper"
					}
				}
				group := "public"
				if ch["is_private"] == true {
					group = "private"
				}
				if members[cid] {
					group = "member"
				}
				all[cid] = pluginapi.Choice{ID: cid, Label: label, Group: group}
			}
			cursor, e = nextCursor(doc)
			if e != nil {
				return pluginapi.StepResult{}, e
			}
			if cursor == "" {
				break
			}
			if seen[cursor] {
				return pluginapi.StepResult{}, errAPI
			}
			seen[cursor] = true
		}
	}
	choices := []pluginapi.Choice{{ID: "auto", Label: "All channels the bot is invited to"}}
	keys := []string{}
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		choices = append(choices, all[k])
	}
	if len(in) == 0 {
		return pluginapi.StepResult{OK: true, Choices: choices}, nil
	}
	var v struct {
		Channels []string `json:"channels"`
	}
	if json.Unmarshal(in, &v) != nil || len(v.Channels) == 0 {
		return pluginapi.StepResult{Choices: choices, Messages: []string{"Choose at least one channel"}}, nil
	}
	for _, id := range v.Channels {
		if id == "auto" {
			if len(v.Channels) != 1 {
				return pluginapi.StepResult{Choices: choices, Messages: []string{"Choose All invited channels alone"}}, nil
			}
			return pluginapi.StepResult{OK: true, Data: json.RawMessage(`{"channels":"auto"}`)}, nil
		}
		if !members[id] && all[id].Group == "public" {
			if _, err := postJSON(ctx, c, "conversations.join", map[string]any{"channel": id}); err != nil {
				return pluginapi.StepResult{Choices: choices, Messages: []string{"Could not join the selected channel. Try again or invite ChatKeeper."}}, nil
			}
			members[id] = true
		}
		if !members[id] {
			return pluginapi.StepResult{Choices: choices, Messages: []string{"Invite the bot to the selected channel: /invite @ChatKeeper, then try again."}}, nil
		}
	}
	b, _ := json.Marshal(map[string]any{"channels": v.Channels})
	return pluginapi.StepResult{OK: true, Data: b}, nil
}
