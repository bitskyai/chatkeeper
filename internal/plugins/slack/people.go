package slack

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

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

// bot reports whether a users.list member is an app or bot that can react
// with its own user id (design §2.3, Who > Apps & bots). Deleted accounts,
// Slackbot and Workflow Builder's own bots are not offered: they cannot be
// told to react.
func bot(u map[string]any) bool {
	if u["deleted"] == true || u["is_workflow_bot"] == true || str(u["id"]) == "USLACKBOT" {
		return false
	}
	return u["is_bot"] == true || u["is_app_user"] == true
}

// self is how Slack knows this app itself: the bot user and bot id that
// auth.test answers for the bot token, and the app id. Its 📥 and ⏳ would
// otherwise start the workflow (design §2.3), so a member who is self is
// never listed, and a save refuses it. Names are never compared: an app
// can be renamed at any time.
type self map[string]bool

// whoAmI asks auth.test who the bot token is. When Slack does not answer,
// only the app id (when known) is self.
func whoAmI(ctx context.Context, c *Client, appID string) self {
	out := self{}
	if appPattern.MatchString(appID) {
		out[appID] = true
	}
	me, e := c.Call(ctx, "auth.test", nil)
	if e != nil {
		return out
	}
	for _, k := range []string{"user_id", "bot_id"} {
		if v := str(me[k]); v != "" {
			out[v] = true
		}
	}
	return out
}

// is reports a users.list member that is this app's own bot: its user id,
// its bot id or its app id is self's.
func (s self) is(u map[string]any) bool {
	profile, _ := u["profile"].(map[string]any)
	for _, v := range []any{u["id"], profile["bot_id"], profile["api_app_id"]} {
		if v := str(v); v != "" && s[v] {
			return true
		}
	}
	return false
}

// ids is self as a sorted list, for WorkspaceFacts.Self.
func (s self) ids() []string {
	return slices.Sorted(maps.Keys(s))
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

// botLabel is the name Slack shows for an app or bot: its real name, else
// its display name, else its handle. Slack shows no @handle for apps.
func botLabel(u map[string]any) string {
	profile, _ := u["profile"].(map[string]any)
	for _, v := range []any{u["real_name"], profile["real_name"], profile["display_name"], u["name"]} {
		if s := strings.TrimSpace(str(v)); s != "" {
			return s
		}
	}
	return str(u["id"])
}

// memberChoice is the only place that decides who is listed and as what.
// ok is false for a member who is not offered. Group carries the kind
// (pluginapi.KindBot; empty for a person).
func memberChoice(u map[string]any, me self) (pluginapi.Choice, bool) {
	uid := str(u["id"])
	switch {
	case !id(uid, "user"):
		return pluginapi.Choice{}, false
	case person(u):
		return pluginapi.Choice{ID: uid, Label: memberLabel(u)}, true
	case bot(u) && !me.is(u):
		return pluginapi.Choice{ID: uid, Label: botLabel(u), Group: pluginapi.KindBot}, true
	}
	return pluginapi.Choice{}, false
}
