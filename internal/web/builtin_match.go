package web

import (
	"encoding/json"

	"github.com/bitskyai/chatkeeper/internal/cleanup"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// rootMatches applies the trigger rule to a stored root, normalized like the
// live session when the plugin can.
func rootMatches(entry config.Entry, m pluginapi.Message) bool {
	ts, _ := m["ts"].(string)
	thread, _ := m["thread_ts"].(string)
	root := pluginapi.Root{TS: ts, ThreadTS: thread}
	if rr, ok := entry.Plugin.Content().(pluginapi.RootReactions); ok {
		root.Reactions = rr.RootReactions(m)
	} else {
		raw, _ := json.Marshal(m["reactions"])
		var rs []struct {
			Name  string   `json:"name"`
			Users []string `json:"users"`
			Count int      `json:"count"`
		}
		_ = json.Unmarshal(raw, &rs)
		for _, r := range rs {
			root.Reactions = append(root.Reactions, pluginapi.Reaction{Name: r.Name, Users: r.Users, Count: max(r.Count, len(r.Users))})
		}
	}
	ok, e := core.Matches(entry.Workspace.Trigger, root)
	return ok && e == nil
}

// threadMatches applies the trigger rule to the stored thread: to its root,
// and to every reply when the Delete step counts reactions anywhere in the
// thread (live capture archives on reply reactions; polling sees only the
// root, see pluginapi.TriggerScope).
func threadMatches(entry config.Entry, msgs []pluginapi.Message) bool {
	if len(msgs) == 0 {
		return false
	}
	if rootMatches(entry, msgs[0]) {
		return true
	}
	if !entry.Workspace.Workflow.Delete.InThread {
		return false
	}
	ts, _ := msgs[0]["ts"].(string)
	for _, m := range msgs[1:] {
		reply := pluginapi.Message{}
		for k, v := range m {
			reply[k] = v
		}
		reply["ts"], reply["thread_ts"] = ts, ts
		if rootMatches(entry, reply) {
			return true
		}
	}
	return false
}

// approved reports whether a cleanup owner's delete-approval reaction is on
// the stored thread (its root, or any message when the Delete step allows).
// The platform attests who reacted.
func approved(ws pluginapi.Workspace, msgs []pluginapi.Message) bool {
	t := ws.CleanupApproval()
	return t.Who == "owner" && len(t.Reactions) > 0 && len(t.Owners) > 0 && cleanup.ThreadApproved(ws, msgs)
}
