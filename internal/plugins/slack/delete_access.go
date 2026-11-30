package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/url"

	"strings"
)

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

// DeleteAccess says what the User OAuth Token may delete, without enabling
// deletion. For the saved token and with a fact store (the dashboard) it
// answers from the snapshot and never calls Slack itself; the first answer
// waits for the first read. Otherwise it checks now.
func (Plugin) DeleteAccess(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env, token string) pluginapi.DeleteAccess {
	if token == "" || env.Facts == nil || w.ID == "" || token != env.Credentials["cleanup_token"] {
		return liveDeleteAccess(ctx, w, env, token)
	}
	s := snapshotOf(w, env)
	if !s.usable() || !s.wanted(pluginapi.FactAdmin) {
		return liveDeleteAccess(ctx, w, env, token)
	}
	s.awaitFirst(ctx, pluginapi.FactAdmin, pluginapi.FactHealth)
	var health healthFact
	if s.load(pluginapi.FactHealth, &health); health.UserRejected {
		return pluginapi.DeleteAccess{Level: "none", Note: "Your token could not be verified.", Fix: "Reinstall the app in this workspace and copy a fresh User OAuth Token."}
	}
	var fact adminFact
	if !s.load(pluginapi.FactAdmin, &fact) {
		return pluginapi.DeleteAccess{}
	}
	return pluginapi.DeleteAccess{Level: fact.Level, Name: fact.Name, Who: pluginapi.Identity{TeamID: fact.TeamID, UserID: fact.UserID}, Note: fact.Note, Fix: fact.Fix}
}

// liveDeleteAccess asks Slack now.
func liveDeleteAccess(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env, token string) pluginapi.DeleteAccess {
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
		if errors.As(e, &api) && rejectedCodes[api.code] {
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
		var api apiError
		if !errors.As(e, &api) || api.code == "internal_error" || api.code == "fatal_error" || api.code == "service_unavailable" || api.code == "request_timeout" || api.code == "ratelimited" {
			return pluginapi.DeleteAccess{}, errors.New("cannot reach Slack to verify the credential owner. Try again shortly")
		}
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
