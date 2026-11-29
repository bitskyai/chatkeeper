package slack

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"time"
)

// Built-in workflow support (docs/design/static-workflow.md): ChatKeeper runs
// archive, save file, notify and delete itself on the trigger reaction, so it
// works on Slack's Free plan, where Workflow Builder custom steps do not.

// RootReactions implements pluginapi.RootReactions with the live session's
// normalization, so "+1" also matches every skin tone on a stored root.
func (Hooks) RootReactions(m pluginapi.Message) []pluginapi.Reaction {
	b, e := json.Marshal(m)
	if e != nil {
		return nil
	}
	var raw map[string]any
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	root, e := normalizeRoot(raw)
	if e != nil {
		return nil
	}
	return foldTones(root.Reactions)
}

// Notify implements pluginapi.Notifier: reactions.add (reactions:write) on
// the root and/or chat.postMessage (chat:write) as a reply in the thread.
func (Plugin) Notify(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env, k pluginapi.Key, n pluginapi.Notice) error {
	token := env.Credentials["bot_token"]
	if !validToken(token, "xoxb-") || !id(k.Channel, "channel") || !id(k.RootTS, "ts") {
		return pluginapi.ErrInvalid
	}
	client := NewClient(token, env.HTTP)
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if n.Remove {
		if n.Text != "" || !reactionPattern.MatchString(n.Reaction) {
			return pluginapi.ErrInvalid
		}
		_, e := postJSON(c, client, "reactions.remove", map[string]any{"channel": k.Channel, "timestamp": k.RootTS, "name": n.Reaction})
		var api apiError
		if e != nil && !(errors.As(e, &api) && (api.code == "no_reaction" || api.code == "message_not_found" || api.code == "thread_not_found")) {
			return errors.New("Slack did not remove the reaction: " + pluginapi.Redact(e.Error()))
		}
		return nil
	}
	if n.Reaction != "" {
		if !reactionPattern.MatchString(n.Reaction) {
			return pluginapi.ErrInvalid
		}
		_, e := postJSON(c, client, "reactions.add", map[string]any{"channel": k.Channel, "timestamp": k.RootTS, "name": n.Reaction})
		var api apiError
		if e != nil && !(errors.As(e, &api) && api.code == "already_reacted") {
			if errors.As(e, &api) && api.code == "missing_scope" {
				return errors.New("the Slack app lacks reactions:write: add it under OAuth & Permissions > Bot Token Scopes and reinstall, or clear the notify reaction")
			}
			return errors.New("Slack did not add the notify reaction: " + pluginapi.Redact(e.Error()))
		}
	}
	if n.Text != "" {
		_, e := postJSON(c, client, "chat.postMessage", map[string]any{"channel": k.Channel, "thread_ts": k.RootTS, "text": n.Text, "unfurl_links": false, "unfurl_media": false})
		if e != nil {
			var api apiError
			if errors.As(e, &api) && api.code == "missing_scope" {
				return errors.New("the Slack app lacks chat:write: add it under OAuth & Permissions > Bot Token Scopes and reinstall")
			}
			return errors.New("Slack did not post the notify reply: " + pluginapi.Redact(e.Error()))
		}
	}
	return nil
}

// TriggerScope: over Socket Mode a reaction on any message of a thread is
// seen; polling reads only the first message's reactions.
func (Plugin) TriggerScope(realtime bool) (bool, string) {
	if realtime {
		return true, ""
	}
	return false, "ChatKeeper checks Slack every two minutes without instant mode, and then only sees reactions on the first message of a thread: react there."
}
