package slack

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sort"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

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
	me := whoAmI(ctx, c, app)
	members, e := fetchMembers(ctx, c)
	for _, u := range members {
		if choice, ok := memberChoice(u, me); ok {
			out.Members = append(out.Members, choice)
		}
	}
	if e != nil {
		return out, e
	}
	sort.Slice(out.Members, func(i, j int) bool { return out.Members[i].Label < out.Members[j].Label })
	out.Channels = channelChoices(ctx, c, team)
	return out, nil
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

func (Plugin) SetupPeople(ctx context.Context, _ pluginapi.SetupState, env pluginapi.Env) ([]pluginapi.Choice, error) {
	setup, err := (Plugin{}).CleanupSetup(ctx, pluginapi.Workspace{}, env)
	return setup.Members, err
}

// fetchMembers reads every member record of the workspace, as Slack returns
// them: people, bots and deactivated accounts alike. On an error it returns
// what was read so far.
func fetchMembers(ctx context.Context, c *Client) ([]map[string]any, error) {
	var out []map[string]any
	cursor := ""
	seen := map[string]bool{}
	for {
		doc, e := c.Call(ctx, "users.list", url.Values{"limit": {"200"}, "cursor": {cursor}})
		if e != nil {
			return out, errors.New("cannot load workspace members. Add users:read to Bot Token Scopes and reinstall; then retry")
		}
		members, _ := doc["members"].([]any)
		for _, v := range members {
			if u, _ := v.(map[string]any); u != nil {
				out = append(out, u)
			}
		}
		meta, _ := doc["response_metadata"].(map[string]any)
		cursor = str(meta["next_cursor"])
		if cursor == "" {
			return out, nil
		}
		if seen[cursor] {
			return out, errors.New("member pagination repeated; retry")
		}
		seen[cursor] = true
	}
}
