package slack

import (
	"context"
	"encoding/json"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"

	"net/url"
	"regexp"
)

var appPattern = regexp.MustCompile(`^A[A-Z0-9]{2,30}$`)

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

// Settings pages, by the last part of their address. general and
// socket-mode were opened on a real workspace. oauth, app-manifest and
// install-on-team follow the same form but nobody has opened them yet:
// they are live gate G3 of docs/design/v2-non-technical.md and stay off
// until it passes. A page that is off opens the list of apps, the fallback
// the design names, and the words beside every link already name the page
// to click. Passing G3 means setting the three to true here.
const (
	pageTokens   = "oauth"
	pageBasic    = "general"
	pageManifest = "app-manifest"
	pageInstall  = "install-on-team"
)

var deepPages = map[string]bool{pageBasic: true, "socket-mode": true, pageTokens: false, pageManifest: false, pageInstall: false}

// settingsPage is AppSettingsURL for a page known to open, else AppsURL.
func settingsPage(teamID, appID, page string) string {
	if !deepPages[page] {
		return AppsURL
	}
	return AppSettingsURL(teamID, appID, page)
}

// slotLinks says where each token is copied from: the two OAuth tokens on
// OAuth & Permissions, the App-Level Token on Basic Information. Until the
// app is known every link opens the list of apps.
func slotLinks(teamID, appID string) map[string]string {
	tokens := settingsPage(teamID, appID, pageTokens)
	return map[string]string{"cleanup_token": tokens, "bot_token": tokens, "app_token": settingsPage(teamID, appID, pageBasic)}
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
