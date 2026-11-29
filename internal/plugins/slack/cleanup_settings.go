package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/url"
	"sort"
	"strings"
)

const cleanupDetails = `A bot token (xoxb-) deletes only its own posts. For other people's posts, use an admin/owner User OAuth Token (xoxp-) and enable “Delete messages posted by others”. History scopes compare complete live threads; users:read verifies identity. Workspace permissions still apply. Credentials stay in the credential store and are never displayed.`

const cleanupOwnNote = "The bot token you already set up (xoxb-) deletes the bot's own posts, so no extra credential is needed. Paste a token below only to replace it. To delete other people's messages, turn on “Delete messages posted by others” for the User OAuth Token steps."

var cleanupSteps = []pluginapi.CleanupStep{
	{Text: "Open **OAuth & Permissions** in your Slack app settings.", Help: HelpUserScopes, Link: true},
	{Text: "Under **User Token Scopes** (not Bot Token Scopes) click **Add an OAuth Scope** and add:", Copy: cleanupUserScopes},
	{Text: "Scroll up and click **Reinstall to Workspace**, then **Allow**.", Help: HelpInstallApp},
	{Text: "Copy the **User OAuth Token**. It starts with xoxp-. Do not copy the **Bot User OAuth Token** (xoxb-) below it.", Help: HelpCopyUserToken},
	{Text: "Paste it below, click **Test**, then save."},
}

func (Plugin) CleanupSetup(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env) (pluginapi.CleanupSetup, error) {
	out := pluginapi.CleanupSetup{Title: "Delete from Slack after archiving", WizardTitle: "Clean up Slack (optional)", Steps: cleanupSteps, OwnNote: cleanupOwnNote, Details: cleanupDetails, OAuthHelp: HelpUserScopes, Help: cleanupHelp}
	var raw map[string]any
	_ = json.Unmarshal(w.Settings, &raw)
	c := NewClient(env.Credentials["bot_token"], env.HTTP)
	team, app := str(raw["team_id"]), str(raw["app_id"])
	if !appPattern.MatchString(app) {
		if me, e := c.Call(ctx, "auth.test", nil); e == nil && me["team_id"] == team {
			if b := str(me["bot_id"]); b != "" {
				if doc, e := c.Call(ctx, "bots.info", url.Values{"bot": {b}}); e == nil {
					bot, _ := doc["bot"].(map[string]any)
					app = str(bot["app_id"])
				}
			}
		}
	}
	if id(team, "team") && appPattern.MatchString(app) {
		out.OAuthURL = "https://app.slack.com/app-settings/" + team + "/" + app + "/oauth"
	}
	reactions, _ := reactionChoices(ctx, nil, env)
	out.Reactions = reactions.Choices
	cursor := ""
	seen := map[string]bool{}
	for {
		doc, e := c.Call(ctx, "users.list", url.Values{"limit": {"200"}, "cursor": {cursor}})
		if e != nil {
			return out, errors.New("cannot load workspace members. Add users:read to Bot Token Scopes and reinstall; then retry")
		}
		members, _ := doc["members"].([]any)
		for _, v := range members {
			u, _ := v.(map[string]any)
			uid := str(u["id"])
			if !id(uid, "user") || u["deleted"] == true {
				continue
			}
			profile, _ := u["profile"].(map[string]any)
			name := str(profile["display_name"])
			if name == "" {
				name = str(u["real_name"])
			}
			if name == "" {
				name = str(u["name"])
			}
			out.Members = append(out.Members, pluginapi.Choice{ID: uid, Label: name + " (@" + str(u["name"]) + ")"})
		}
		meta, _ := doc["response_metadata"].(map[string]any)
		cursor = str(meta["next_cursor"])
		if cursor == "" {
			break
		}
		if seen[cursor] {
			return out, errors.New("member pagination repeated; retry")
		}
		seen[cursor] = true
	}
	sort.Slice(out.Members, func(i, j int) bool { return out.Members[i].Label < out.Members[j].Label })
	return out, nil
}
func tokenKind(token string) string {
	switch {
	case validToken(token, "xoxb-"):
		return "bot token (xoxb-)"
	case validToken(token, "xoxp-"):
		return "user token (xoxp-)"
	}
	return ""
}

// DescribeCleanupCredential names the saved credential's type, and for a user
// token the account it belongs to. It never includes the token.
func (Plugin) DescribeCleanupCredential(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env, token string) string {
	kind := tokenKind(token)
	if kind == "" {
		return "unrecognized token"
	}
	if validToken(token, "xoxp-") {
		if name := ownerName(ctx, NewClient(token, env.HTTP), token); name != "" {
			return kind + " of @" + name
		}
	}
	return kind
}

func ownerName(ctx context.Context, c *Client, token string) string {
	me, _, e := authTest(ctx, c, token)
	if e != nil {
		return ""
	}
	doc, e := c.Call(ctx, "users.info", url.Values{"user": {str(me["user_id"])}})
	if e != nil {
		return ""
	}
	u, _ := doc["user"].(map[string]any)
	return str(u["name"])
}

func (Plugin) TestCleanupCredential(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env, token string, others, pasted bool) error {
	e := testCleanupCredential(ctx, w, env, token, others, pasted)
	if e != nil && !pasted && tokenKind(token) != "" && !strings.HasPrefix(e.Error(), "No new token pasted") {
		return errors.New("No new token pasted — tested the saved " + tokenKind(token) + ". " + e.Error())
	}
	return e
}

func testCleanupCredential(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env, token string, others, pasted bool) error {
	if token == "" {
		//lint:ignore ST1005 shown to the user verbatim as a full sentence
		return errors.New("No token pasted and none saved. Paste the User OAuth Token (xoxp-) from OAuth & Permissions, or a bot token (xoxb-) for the bot's own posts only")
	}
	if !validToken(token, "xoxp-") && !validToken(token, "xoxb-") {
		//lint:ignore ST1005 shown to the user verbatim as a full sentence
		return errors.New("That does not look like a Slack token. Paste the User OAuth Token (xoxp-) from OAuth & Permissions, or a bot token (xoxb-) for own posts only")
	}
	if others && !validToken(token, "xoxp-") {
		if !pasted {
			//lint:ignore ST1005 shown to the user verbatim as a full sentence
			return errors.New("No new token pasted — tested the saved bot token (xoxb-). To delete other people's messages, paste the User OAuth Token (xoxp-) from the OAuth & Permissions page, or turn off “Delete messages posted by others” for bot-only cleanup.")
		}
		//lint:ignore ST1005 shown to the user verbatim as a full sentence
		return errors.New("You pasted a Bot User OAuth Token (xoxb-). To delete other people's messages, paste the User OAuth Token (xoxp-) from the same page.")
	}
	c := NewClient(token, env.HTTP)
	me, scopes, e := authTest(ctx, c, token)
	if e != nil {
		var api apiError
		if errors.As(e, &api) {
			return fmt.Errorf("slack rejected the credential (%s). Reinstall the app in this workspace and copy a fresh OAuth token", api.code)
		}
		return errors.New("cannot reach Slack to test the credential. Check your connection and retry")
	}
	var raw map[string]any
	_ = json.Unmarshal(w.Settings, &raw)
	if me["team_id"] != raw["team_id"] || !id(me["user_id"], "user") {
		return errors.New("credential belongs to a different workspace; reinstall in this workspace and copy its OAuth token")
	}
	section := "User Token Scopes"
	if strings.HasPrefix(token, "xoxb-") {
		section = "Bot Token Scopes"
	}
	required := cleanupUserScopes
	missing := []string{}
	for _, s := range required {
		if !scopes[s] {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing scopes: %s. Add them under OAuth & Permissions > %s, reinstall the app, and paste the new token", strings.Join(missing, ", "), section)
	}
	doc, e := c.Call(ctx, "users.info", url.Values{"user": {str(me["user_id"])}})
	if e != nil {
		return errors.New("cannot verify credential owner. Add users:read, reinstall, and retry")
	}
	u, _ := doc["user"].(map[string]any)
	if u["id"] != me["user_id"] {
		return errors.New("credential owner identity mismatch; copy a fresh token")
	}
	if others && u["is_admin"] != true && u["is_owner"] != true {
		who := "This account"
		if n := str(u["name"]); n != "" {
			who = "@" + n
		}
		return errors.New(who + " is not a workspace admin or owner. Slack only lets admins and owners delete other people's messages; ask one to authorize the app and paste their User OAuth Token (xoxp-)")
	}
	return nil
}
