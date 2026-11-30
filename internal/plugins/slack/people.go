package slack

import (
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

// chatKeeperName is the bot name every ChatKeeper app is created with
// (AppManifest: display_information.name and bot_user.display_name).
const chatKeeperName = "chatkeeper"

// ownBot reports a member that is a ChatKeeper app's bot. Its 📥 and ⏳
// would otherwise start the workflow (design §2.3), so it is never listed
// and therefore never accepted by a save, which only takes listed people.
func ownBot(u map[string]any) bool {
	profile, _ := u["profile"].(map[string]any)
	for _, v := range []any{u["name"], u["real_name"], profile["real_name"], profile["display_name"]} {
		name := strings.ToLower(strings.Join(strings.Fields(str(v)), ""))
		if name == chatKeeperName {
			return true
		}
	}
	return false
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
func memberChoice(u map[string]any) (pluginapi.Choice, bool) {
	uid := str(u["id"])
	switch {
	case !id(uid, "user"):
		return pluginapi.Choice{}, false
	case person(u):
		return pluginapi.Choice{ID: uid, Label: memberLabel(u)}, true
	case bot(u) && !ownBot(u):
		return pluginapi.Choice{ID: uid, Label: botLabel(u), Group: pluginapi.KindBot}, true
	}
	return pluginapi.Choice{}, false
}
