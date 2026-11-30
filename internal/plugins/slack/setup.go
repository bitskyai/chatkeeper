package slack

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/coder/websocket"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// AppManifest is the single source for the browser link and example manifest.
const AppManifest = `display_information:
  name: ChatKeeper
  description: Archive threads you mark with a reaction
features:
  bot_user:
    display_name: ChatKeeper
    always_online: false
oauth_config:
  scopes:
    user:
      - chat:write
      - users:read
      - channels:history
      - groups:history
    bot:
      - channels:join
      - channels:history
      - channels:read
      - groups:history
      - groups:read
      - reactions:read
      - files:read
      - users:read
      - emoji:read
      - chat:write
      - reactions:write
settings:
  event_subscriptions:
    bot_events:
      - reaction_added
      - reaction_removed
      - message.channels
      - message.groups
      - channel_rename
      - group_rename
  socket_mode_enabled: true
  org_deploy_enabled: false
  token_rotation_enabled: false
`

var requiredScopes = []string{"channels:history", "channels:read", "groups:history", "groups:read", "reactions:read", "files:read", "users:read"}

// optionalScopes unlock extras; setup continues without them.
var optionalScopes = map[string]string{"emoji:read": "custom workspace emoji in the reaction picker", "chat:write": "optional cleanup of the bot’s own posts and built-in workflow replies", "reactions:write": "optional built-in workflow notify reaction"}

const createBody = `Create the ChatKeeper app in Slack, then paste its two tokens here.
In Slack: pick your workspace → Next → Create → Install to Workspace → Allow.`

// createTrouble is shown collapsed under "Having trouble?" on the connect screen.
const createTrouble = `Where are the tokens? In Slack, open OAuth & Permissions and copy the Bot User OAuth Token and the User OAuth Token. Paste them together or one at a time, in any order. Without the User OAuth Token ChatKeeper saves threads but can't delete them.
Slack shows Request to install? Your workspace needs an admin to approve new apps. This page keeps your place; come back when it is approved.
Slack shows a different screen? Choose Paste a manifest, Continue, switch to YAML and paste the app manifest below.`

// Slack has no API that creates app-level tokens (apps.manifest.create returns
// only the app id and OAuth credentials), so this step guides the user through
// the one manual page and then verifies the result. Backticked values that match
// a Copy entry render inline with a copy button.
const appTokenBody = `Optional, recommended: with an app-level token ChatKeeper archives a thread the moment someone reacts, on any message; without it ChatKeeper polls every two minutes and only sees reactions on the first message of a thread.

Slack has no API that creates this token, so it takes one minute by hand:
1. Click Open Basic Information below, scroll down to App-Level Tokens and click Generate Token and Scopes.
2. Token Name: ` + "`chatkeeper`" + `
3. Click Add Scope and choose ` + "`connections:write`" + ` (the only scope it needs).
4. Click Generate, then Copy the token (it starts with xapp-) and click Done.
5. Click Open Socket Mode below and make sure Enable Socket Mode is switched on.
6. Paste the token below and save it (Test connection checks it first).`

const appTokenUpgrade = "Make it instant"

// appTokenNeed is the one line shown while no app token is saved. Simple
// screens never say "workflow", so the steps are called automation steps.
const appTokenNeed = "Automation steps and instant capture need the app token (xapp-)."

// appTokenFix labels the link to the paste box.
const appTokenFix = "Paste app token"

func (Plugin) SetupFlow() []pluginapi.SetupStep {
	return []pluginapi.SetupStep{
		{ID: "connect", Title: "Connect Slack", Kind: "form", Body: createBody, Trouble: createTrouble,
			Links:           []pluginapi.Link{{Label: "Create ChatKeeper in Slack", URL: CreateAppURL(), Help: HelpCreateApp}},
			Copy:            []pluginapi.CopyText{{Label: "App manifest (YAML)", Value: AppManifest}},
			Help:            []string{HelpInstallApp, HelpCopyBotToken, HelpCopyUserToken, HelpBotScopes},
			CredentialSlots: []pluginapi.CredentialSlot{{Key: "bot_token", Label: "ChatKeeper's token", Prefix: "xoxb-", Required: true}, {Key: "cleanup_token", Label: "Your token", Prefix: "xoxp-"}, {Key: "app_token", Label: "Instant mode · optional, add later", Prefix: "xapp-"}},
			Schema:          json.RawMessage(`{"type":"object","properties":{"bot_token":{"type":"string","title":"ChatKeeper's token","x-secret":true},"cleanup_token":{"type":"string","title":"Your token","x-secret":true}},"required":["bot_token"]}`),
			Run:             validateConnect, Test: validateConnect},
		{ID: "app_token", Deferred: true, Title: "Add the app-level token", Kind: "form", Body: appTokenBody, Copy: []pluginapi.CopyText{{Label: "Token Name", Value: AppTokenName}, {Label: "Scope", Value: AppTokenScope}}, Schema: json.RawMessage(`{"type":"object","properties":{"app_token":{"type":"string","title":"App-Level Token (xapp-)","x-secret":true,"x-help":"app_token"}}}`), Help: []string{HelpAppToken, HelpSocketMode}, Prepare: appTokenLinks, Run: validateApp, Test: validateApp, Skip: "Continue with polling only", SkipNote: "Polling only: ChatKeeper checks for reactions on the first message of each thread every two minutes; reactions on replies need live events. Use Make it instant on the dashboard to add an app-level token later.", Upgrade: appTokenUpgrade, UpgradeNeed: appTokenNeed, UpgradeFix: appTokenFix},
		{ID: "channels", Title: "Choose channels", Kind: "choose", Body: "Choose All invited channels, or a channel below. Private channels appear after inviting the bot. If a channel says invite the bot, open that channel and type /invite @ChatKeeper, then refresh this page.", Schema: json.RawMessage(`{"type":"object","properties":{"channels":{"type":"array","title":"Channels","items":{"type":"string"},"x-widget":"channel-picker","x-help":"invite_bot"}}}`), Help: []string{HelpInviteBot}, Run: setupChannels, Prepare: func(ctx context.Context, st pluginapi.SetupState, env pluginapi.Env) (pluginapi.StepResult, error) {
			return setupChannels(ctx, st, nil, env)
		}},
		{ID: "trigger", Title: "Choose reactions", Kind: "form", Body: "Pick one or more reactions. With live events (Socket Mode), adding one to any message in a thread, the first message or a reply, archives the whole thread instantly. Polling only reads reactions on the first message of each thread, so without an app-level token react on the first message. Skin tones count: :+1: matches every tone; type a toned name such as +1::skin-tone-3 to require that tone.", Schema: json.RawMessage(`{"type":"object","properties":{"reactions":{"type":"array","title":"Trigger reactions","items":{"type":"string"},"default":["file_cabinet"],"x-widget":"reaction-picker"},"match":{"type":"string","title":"Archive when","enum":["any","all"],"default":"any"}},"required":["reactions"]}`), Prepare: reactionChoices, Run: setupTrigger},
		{ID: "ready", Title: "Connection ready", Kind: "instructions", Body: "Your connection is ready. Next choose where to save your archived threads."},
	}
}

// AppTokenScope is the only scope an app-level token needs for Socket Mode.
const AppTokenScope = "connections:write"

// AppTokenName is the suggested name for the app-level token.
const AppTokenName = "chatkeeper"

// CreateAppURL opens Slack's create-from-manifest dialog prefilled with AppManifest.
func CreateAppURL() string {
	return "https://api.slack.com/apps?new_app=1&manifest_yaml=" + url.QueryEscape(AppManifest)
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

// validateBot is both the Test connection action and the Continue check.
func validateBot(ctx context.Context, _ pluginapi.SetupState, _ json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
	token := env.Credentials["bot_token"]
	if !validToken(token, "xoxb-") {
		return pluginapi.StepResult{FieldErrors: map[string]string{"bot_token": "Paste the Bot User OAuth Token starting with xoxb-"}}, nil
	}
	c := NewClient(token, env.HTTP)
	doc, granted, e := authTest(ctx, c, token)
	if e != nil {
		var api apiError
		if errors.As(e, &api) {
			return pluginapi.StepResult{Messages: []string{"Bot token is invalid (" + api.code + "). Copy the Bot User OAuth Token from Install App or OAuth & Permissions."}, Checks: []pluginapi.Check{{Label: "Bot token", Detail: "rejected by Slack: " + api.code}}}, nil
		}
		return pluginapi.StepResult{Messages: []string{"Could not connect to Slack. Check your network and try again."}, Checks: []pluginapi.Check{{Label: "Slack API", Detail: "unreachable"}}}, nil
	}
	if !id(doc["team_id"], "team") || !id(doc["user_id"], "user") {
		return pluginapi.StepResult{Messages: []string{"Bot token is invalid. Copy the Bot User OAuth Token from Install App or OAuth & Permissions."}}, nil
	}
	checks := []pluginapi.Check{
		{Label: "Workspace", Detail: strings.TrimSpace(str(doc["team"]) + " (" + str(doc["team_id"]) + ")"), OK: true},
		{Label: "Bot user", Detail: strings.TrimSpace("@" + str(doc["user"]) + " (" + str(doc["user_id"]) + ")"), OK: true},
	}
	appID := ""
	if bot := str(doc["bot_id"]); bot != "" {
		if info, e := c.Call(ctx, "bots.info", url.Values{"bot": {bot}}); e == nil {
			if b, ok := info["bot"].(map[string]any); ok && appPattern.MatchString(str(b["app_id"])) {
				appID = str(b["app_id"])
				checks = append(checks, pluginapi.Check{Label: "Slack app", Detail: appID, OK: true})
			}
		}
	}
	missing := []string{}
	for _, s := range requiredScopes {
		if !granted[s] {
			missing = append(missing, s)
		}
		checks = append(checks, pluginapi.Check{Label: "Scope " + s, Detail: grantedText(granted[s]), OK: granted[s]})
	}
	optional := []string{}
	for s := range optionalScopes {
		optional = append(optional, s)
	}
	sort.Strings(optional)
	for _, s := range optional {
		detail := grantedText(granted[s]) + " (optional: " + optionalScopes[s] + ")"
		checks = append(checks, pluginapi.Check{Label: "Scope " + s, Detail: detail, OK: granted[s], Optional: true})
	}
	if len(missing) > 0 {
		return pluginapi.StepResult{Checks: checks, Messages: []string{"Missing scopes: " + strings.Join(missing, ", ") + ". Add these bot permissions in OAuth & Permissions, then reinstall the app."}}, nil
	}
	data := map[string]any{"team_id": doc["team_id"], "team_name": doc["team"]}
	if appID != "" {
		data["app_id"] = appID
	}
	b, _ := json.Marshal(data)
	msg := "✓ ChatKeeper's token · " + str(doc["team"])
	return pluginapi.StepResult{OK: true, Data: b, Checks: checks, Messages: []string{msg}}, nil
}

var appPattern = regexp.MustCompile(`^A[A-Z0-9]{2,30}$`)

func grantedText(ok bool) string {
	if ok {
		return "granted"
	}
	return "missing"
}

// AppsURL lists the user's Slack apps; it is the fallback when ids are unknown.
const AppsURL = "https://api.slack.com/apps"

// AppSettingsURL is an app's settings page. Slack moved app settings to
// app.slack.com/app-settings/<team>/<app>/<page>; the old
// api.slack.com/apps/<app>/<page> deep links no longer resolve.
func AppSettingsURL(teamID, appID, page string) string {
	if !id(teamID, "team") || !appPattern.MatchString(appID) {
		return AppsURL
	}
	return "https://app.slack.com/app-settings/" + teamID + "/" + appID + "/" + page
}

// AppLinks deep-links the app's own settings pages once its ids are known.
func AppLinks(teamID, appID string) []pluginapi.Link {
	if AppSettingsURL(teamID, appID, "general") == AppsURL {
		return []pluginapi.Link{{Label: "Open your Slack apps", URL: AppsURL, Help: HelpAppToken}}
	}
	return []pluginapi.Link{{Label: "Open Basic Information (App-Level Tokens)", URL: AppSettingsURL(teamID, appID, "general"), Help: HelpAppToken}, {Label: "Open Socket Mode", URL: AppSettingsURL(teamID, appID, "socket-mode"), Help: HelpSocketMode}}
}

// botApp resolves the workspace and the app that own the bot token: auth.test
// gives the team and bot id and bots.info (users:read) maps the bot to its app.
// Unresolved ids are "".
func botApp(ctx context.Context, env pluginapi.Env) (teamID, appID string) {
	token := env.Credentials["bot_token"]
	if !validToken(token, "xoxb-") {
		return "", ""
	}
	c := NewClient(token, env.HTTP)
	doc, _, e := authTest(ctx, c, token)
	if e != nil {
		return "", ""
	}
	if id(doc["team_id"], "team") {
		teamID = str(doc["team_id"])
	}
	if str(doc["bot_id"]) == "" {
		return teamID, ""
	}
	info, e := c.Call(ctx, "bots.info", url.Values{"bot": {str(doc["bot_id"])}})
	if e != nil {
		return teamID, ""
	}
	if b, ok := info["bot"].(map[string]any); ok && appPattern.MatchString(str(b["app_id"])) {
		appID = str(b["app_id"])
	}
	return teamID, appID
}

// expectedApp picks the ids for settings links: the live bot token lookup
// first, else the ids saved by the bot token step or the workspace settings.
func expectedApp(ctx context.Context, st pluginapi.SetupState, env pluginapi.Env) (teamID, appID string) {
	teamID, appID = botApp(ctx, env)
	var t, a string
	_ = json.Unmarshal(st["team_id"], &t)
	_ = json.Unmarshal(st["app_id"], &a)
	if !id(teamID, "team") {
		teamID = t
	}
	if !appPattern.MatchString(appID) {
		appID = a
	}
	return teamID, appID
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

// verifiedApp resolves the app the current bot token belongs to. A live
// lookup always wins over saved ids, which go stale when the bot token is
// rotated; saved ids are used only when no bot token is available. why
// explains an empty appID.
func verifiedApp(ctx context.Context, st pluginapi.SetupState, env pluginapi.Env) (teamID, appID, why string) {
	if validToken(env.Credentials["bot_token"], "xoxb-") {
		teamID, appID = botApp(ctx, env)
		if appID == "" {
			return teamID, "", "the auth.test/bots.info lookup failed"
		}
		return teamID, appID, ""
	}
	_ = json.Unmarshal(st["team_id"], &teamID)
	_ = json.Unmarshal(st["app_id"], &appID)
	if !appPattern.MatchString(appID) {
		return teamID, "", "no bot token or saved app id"
	}
	return teamID, appID, ""
}

// SocketCheck performs one complete Socket Mode handshake.
func SocketCheck(ctx context.Context, c *Client, token string) (pluginapi.Check, bool) {
	check, _, ok := socketHandshake(ctx, c, token)
	return check, ok
}

// socketHandshake also returns the app id from hello's connection_info.
func socketHandshake(ctx context.Context, c *Client, token string) (pluginapi.Check, string, bool) {
	fail := func(detail string) (pluginapi.Check, string, bool) {
		return pluginapi.Check{Label: "Socket Mode", Detail: detail}, "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b, e := c.get(ctx, "POST", "https://slack.com/api/apps.connections.open", token, maxJSON, false)
	if e != nil {
		return fail("could not reach Slack")
	}
	doc, e := parse(b)
	var api apiError
	if errors.As(e, &api) {
		switch api.code {
		case "invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive":
			return fail("Slack rejected the app-level token (" + api.code + "). It may have been revoked or mistyped: click Open Basic Information, generate a new token with " + AppTokenScope + " and paste it")
		case "not_allowed_token_type":
			return fail("this is not an app-level token; paste the token that starts with xapp- from Basic Information > App-Level Tokens")
		case "missing_scope":
			return fail("the token lacks " + AppTokenScope + ". Click Open Basic Information, open the token under App-Level Tokens, click Add Scope and choose " + AppTokenScope + " (or generate a new token with it)")
		case "ratelimited":
			return fail("Slack is rate limiting connections; wait a minute and test again")
		default:
			return fail("Slack refused the connection (" + api.code + "). Click Open Socket Mode and switch on Enable Socket Mode, then test again")
		}
	}
	if e != nil || SocketURL(str(doc["url"])) != nil {
		return fail("Slack returned an invalid Socket Mode address")
	}
	conn, _, e := websocket.Dial(ctx, str(doc["url"]), &websocket.DialOptions{HTTPClient: c.http})
	if e != nil {
		return fail("the Socket Mode websocket could not connect. Check that Enable Socket Mode is on and your network allows wss:// to slack.com")
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	_, raw, e := conn.Read(ctx)
	if e != nil {
		return fail("connected, but Slack sent no hello")
	}
	var hello struct {
		Type string `json:"type"`
		Info struct {
			AppID string `json:"app_id"`
		} `json:"connection_info"`
	}
	if json.Unmarshal(raw, &hello) != nil || hello.Type != "hello" {
		return fail("connected, but Slack did not confirm the session")
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	appID := ""
	if appPattern.MatchString(hello.Info.AppID) {
		appID = hello.Info.AppID
	}
	return pluginapi.Check{Label: "Socket Mode", Detail: "connected (hello received)", OK: true}, appID, true
}

func reactionChoices(ctx context.Context, _ pluginapi.SetupState, env pluginapi.Env) (pluginapi.StepResult, error) {
	choices := []pluginapi.Choice{}
	var messages []string
	token := env.Credentials["bot_token"]
	if validToken(token, "xoxb-") {
		custom, e := customEmoji(ctx, NewClient(token, env.HTTP))
		var api apiError
		switch {
		case e == nil:
			choices = append(choices, custom...)
		case errors.As(e, &api) && api.code == "missing_scope":
			messages = append(messages, "Custom workspace emoji need the optional emoji:read permission. Standard emoji are listed; you can still type a custom name.")
		default:
			messages = append(messages, "Custom workspace emoji could not be loaded. You can still type a custom name.")
		}
	}
	return pluginapi.StepResult{OK: true, Choices: append(choices, StandardEmoji()...), Messages: messages}, nil
}

// ReactionNames splits picker and free-text input into unique emoji names.
func ReactionNames(values []string) []string {
	out, seen := []string{}, map[string]bool{}
	for _, v := range values {
		for _, name := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
			name = strings.Trim(name, ":")
			if name != "" && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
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
