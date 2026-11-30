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
	{Text: "The manifest includes these **User Token Scopes**. For an older app, add any missing ones under **User Token Scopes**:", Copy: cleanupUserScopes},
	{Text: "If you changed scopes, click **Reinstall to Workspace**, then **Allow**. A new app from the manifest needs just one install.", Help: HelpInstallApp},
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
			if !id(uid, "user") || !person(u) {
				continue
			}
			out.Members = append(out.Members, pluginapi.Choice{ID: uid, Label: memberLabel(u)})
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
	out.Channels = channelChoices(ctx, c, team)
	return out, nil
}

// person reports whether a users.list member is someone who can react: not
// a deleted account, a bot, an app's user or Slackbot.
func person(u map[string]any) bool {
	for _, k := range []string{"deleted", "is_bot", "is_app_user", "is_workflow_bot"} {
		if u[k] == true {
			return false
		}
	}
	return str(u["id"]) != "USLACKBOT"
}

// memberLabel is "Display name (@handle)"; the handle is left out when it is
// empty or the same as the name, and the id is used when nothing else is set.
func memberLabel(u map[string]any) string {
	profile, _ := u["profile"].(map[string]any)
	handle := str(u["name"])
	name := str(profile["display_name"])
	if name == "" {
		name = str(u["real_name"])
	}
	if name == "" {
		name = str(profile["real_name"])
	}
	switch {
	case name != "" && handle != "" && handle != name:
		return name + " (@" + handle + ")"
	case name != "":
		return name
	case handle != "":
		return "@" + handle
	}
	return str(u["id"])
}

// channelChoices lists the workspace's channels for the trigger picker,
// channels the app is in first (users.conversations), then the others the
// bot can see (conversations.list). Errors return what was read so far: the
// page keeps the saved channels and offers "All channels the app is in".
func channelChoices(ctx context.Context, c *Client, team string) []pluginapi.Choice {
	all := map[string]pluginapi.Choice{}
	for _, method := range []string{"users.conversations", "conversations.list"} {
		cursor := ""
		seen := map[string]bool{}
		for page := 0; page < 50; page++ {
			doc, e := c.Call(ctx, method, url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"200"}, "cursor": {cursor}})
			if e != nil {
				break
			}
			list, _ := doc["channels"].([]any)
			for _, v := range list {
				ch, _ := v.(map[string]any)
				cid := str(ch["id"])
				if !id(cid, "channel") || ch["is_archived"] == true {
					continue
				}
				if t, has := ch["context_team_id"]; has && team != "" && t != team {
					continue
				}
				choice := all[cid]
				choice.ID, choice.Keywords = cid, str(ch["name"])
				choice.Label = "#" + str(ch["name"])
				if str(ch["name"]) == "" {
					choice.Label, choice.Title = "a channel", cid
				}
				if method == "users.conversations" || ch["is_member"] == true {
					choice.Group = "member"
				}
				all[cid] = choice
			}
			cursor, e = nextCursor(doc)
			if e != nil || cursor == "" || seen[cursor] {
				break
			}
			seen[cursor] = true
		}
	}
	out := make([]pluginapi.Choice, 0, len(all))
	for _, ch := range all {
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Group == "member") != (out[j].Group == "member") {
			return out[i].Group == "member"
		}
		return out[i].Label < out[j].Label
	})
	return out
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
	_, err := inspectCleanupCredential(ctx, w, env, token, others, pasted)
	return err
}

// DeleteAccess reuses the deletion credential checks without enabling deletion.
func (Plugin) DeleteAccess(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env, token string) pluginapi.DeleteAccess {
	if token == "" {
		return pluginapi.DeleteAccess{Level: "none", Note: "ChatKeeper can save threads but can't delete them.", Fix: "Paste your User OAuth Token from OAuth & Permissions."}
	}
	access, err := inspectCleanupCredential(ctx, w, env, token, false, true)
	if err != nil {
		return pluginapi.DeleteAccess{Level: "none", Note: "Your token could not be verified.", Fix: err.Error()}
	}
	return access
}

func inspectCleanupCredential(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env, token string, others, pasted bool) (pluginapi.DeleteAccess, error) {
	if token == "" {
		//lint:ignore ST1005 shown to the user verbatim as a full sentence
		return pluginapi.DeleteAccess{}, errors.New("No token pasted and none saved. Paste the User OAuth Token (xoxp-) from OAuth & Permissions, or a bot token (xoxb-) for the bot's own posts only")
	}
	if !validToken(token, "xoxp-") && !validToken(token, "xoxb-") {
		//lint:ignore ST1005 shown to the user verbatim as a full sentence
		return pluginapi.DeleteAccess{}, errors.New("That does not look like a Slack token. Paste the User OAuth Token (xoxp-) from OAuth & Permissions, or a bot token (xoxb-) for own posts only")
	}
	if others && !validToken(token, "xoxp-") {
		if !pasted {
			//lint:ignore ST1005 shown to the user verbatim as a full sentence
			return pluginapi.DeleteAccess{}, errors.New("No new token pasted — tested the saved bot token (xoxb-). To delete other people's messages, paste the User OAuth Token (xoxp-) from the OAuth & Permissions page, or turn off “Delete messages posted by others” for bot-only cleanup.")
		}
		//lint:ignore ST1005 shown to the user verbatim as a full sentence
		return pluginapi.DeleteAccess{}, errors.New("You pasted a Bot User OAuth Token (xoxb-). To delete other people's messages, paste the User OAuth Token (xoxp-) from the same page.")
	}
	c := NewClient(token, env.HTTP)
	me, scopes, e := authTest(ctx, c, token)
	if e != nil {
		var api apiError
		if errors.As(e, &api) {
			return pluginapi.DeleteAccess{}, fmt.Errorf("slack rejected the credential (%s). Reinstall the app in this workspace and copy a fresh OAuth token", api.code)
		}
		return pluginapi.DeleteAccess{}, errors.New("cannot reach Slack to test the credential. Check your connection and retry")
	}
	var raw map[string]any
	_ = json.Unmarshal(w.Settings, &raw)
	if !id(me["team_id"], "team") || raw["team_id"] != nil && me["team_id"] != raw["team_id"] || !id(me["user_id"], "user") {
		return pluginapi.DeleteAccess{}, errors.New("credential belongs to a different workspace; reinstall in this workspace and copy its OAuth token")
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
		return pluginapi.DeleteAccess{}, fmt.Errorf("missing scopes: %s. Add them under OAuth & Permissions > %s, reinstall the app, and paste the new token", strings.Join(missing, ", "), section)
	}
	doc, e := c.Call(ctx, "users.info", url.Values{"user": {str(me["user_id"])}})
	if e != nil {
		return pluginapi.DeleteAccess{}, errors.New("cannot verify credential owner. Add users:read, reinstall, and retry")
	}
	u, _ := doc["user"].(map[string]any)
	if u["id"] != me["user_id"] {
		return pluginapi.DeleteAccess{}, errors.New("credential owner identity mismatch; copy a fresh token")
	}
	if others && u["is_admin"] != true && u["is_owner"] != true {
		who := "This account"
		if n := str(u["name"]); n != "" {
			who = "@" + n
		}
		return pluginapi.DeleteAccess{}, errors.New(who + " is not a workspace admin or owner. Slack only lets admins and owners delete other people's messages; ask one to authorize the app and paste their User OAuth Token (xoxp-)")
	}
	level, note := "own", "@"+str(u["name"])+" · not an admin — only your own messages"
	if validToken(token, "xoxp-") && (u["is_admin"] == true || u["is_owner"] == true) {
		level, note = "all", "@"+str(u["name"])+" · admin — can delete everyone's messages"
	}
	return pluginapi.DeleteAccess{Level: level, Name: "@" + str(u["name"]), Who: pluginapi.Identity{TeamID: str(me["team_id"]), UserID: str(me["user_id"])}, Note: note}, nil
}
