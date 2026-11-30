package slack

import "github.com/bitskyai/chatkeeper/pkg/pluginapi"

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

// memberChoice is the only place that decides who is listed and as what.
// ok is false for a member who is not offered. Group carries the kind
// (pluginapi.KindBot; empty for a person).
func memberChoice(u map[string]any) (pluginapi.Choice, bool) {
	uid := str(u["id"])
	if !id(uid, "user") || !person(u) {
		return pluginapi.Choice{}, false
	}
	return pluginapi.Choice{ID: uid, Label: memberLabel(u)}, true
}
