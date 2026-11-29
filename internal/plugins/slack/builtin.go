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

const builtinRequirements = `Works on every Slack plan, including Free: nothing is built in Slack. ChatKeeper runs the steps itself whenever the archive reaction is used, while it is running and connected.`

// builtinHelp is the "?" guidance for the built-in workflow ("builtin.*"
// keys), served with the other HelpTopics.
var builtinHelp = []pluginapi.HelpTopic{
	{Key: "builtin.mode", Title: "Which mode should I use?", Image: "builtin_mode.png", Illustration: true,
		Alt: "Illustration: the Built-in workflow mode (1), which works on every Slack plan, and the Workflow Builder steps mode (2), which needs a paid plan.",
		Steps: []string{
			"**Built-in workflow** works on every Slack plan, including **Free**. ChatKeeper runs the steps below in this order whenever the archive reaction is used.",
			"**Workflow Builder steps** need a **paid Slack plan** (Slack: custom steps cannot be used on the Free plan). Use them to chain ChatKeeper with other apps such as Google Sheets.",
			"Not sure which plan you have? In Slack click your workspace name > **Tools & settings** > **Workspace settings**; the plan is shown under **Billing**. Slack's API does not report it, so ChatKeeper does not guess.",
		}},
	{Key: "builtin.trigger", Image: "builtin_trigger.png", Illustration: true, Alt: "Illustration: the trigger reactions (1) and the Any/All choice (2).", Title: "Choose the trigger reaction", Steps: []string{
		"Pick one or more emoji. **Any** archives when one of them is used; **All** waits until every one is on the message.",
		"**Who** = **Owners only** ignores reactions from anyone else.",
		"Invite the ChatKeeper app to each channel: in the channel type **/invite @ChatKeeper**. **Channels** = auto captures every channel the app is in.",
	}},
	{Key: "builtin.archive", Image: "builtin_archive.png", Illustration: true, Alt: "Illustration: the always-on archive step (1) and Move archive (2).", Title: "Where the archive is stored", Steps: []string{
		"Every triggered thread is saved and verified in the archive folder. This step is always on.",
		"**Move archive** copies the folder, verifies every thread, then switches over. Capture pauses during the move; the old folder is kept until you delete it.",
	}},
	{Key: "builtin.save_file", Image: "builtin_save_file.png", Illustration: true, Alt: "Illustration: Save thread file (1) and the Export folder (2).", Title: "Save each thread as a file (e.g. Google Drive)", Steps: []string{
		"Turn on **Save thread file** and choose **Markdown**, **JSON** or **Text**.",
		"Set **Export folder** to a folder your cloud drive syncs, for example **Google Drive for desktop**: /Users/you/Google Drive/My Drive/ChatKeeper.",
		"**Subfolder** can use {channel}, {workspace}, {yyyy}, {mm} and {dd}, for example {channel}/{yyyy}-{mm}.",
		"The file is rewritten when the thread gets new replies; it is never duplicated.",
	}},
	{Key: "builtin.notify", Image: "builtin_notify.png", Illustration: true, Alt: "Illustration: the notify Reaction (1) and Reply in thread (2).", Title: "Tell people the thread is archived", Steps: []string{
		"**Reaction** adds an emoji to the message, for example **inbox_tray**. It must differ from the trigger and delete-approval reactions. Needs the **reactions:write** bot scope: add it under **OAuth & Permissions** > **Bot Token Scopes** and **Reinstall to Workspace**.",
		"**Reply in thread** posts one short message with the archive link (needs **chat:write**). It cannot be combined with Delete, because the reply would be archived and deleted too.",
	}},
	{Key: "builtin.delete", Image: "builtin_delete.png", Illustration: true, Alt: "Illustration: the Delete switch (1) and the conditions that must be met (2).", Title: "Delete threads from Slack after archiving", Steps: []string{
		"Off by default. First set up **Settings > Cleanup**: turn it on, choose the owners, the **delete-approval reaction** (for example **:wastebasket:**) and the deletion token.",
		"A thread is deleted only when an owner adds the delete-approval reaction, the archive is complete, and the **undo window** has passed.",
		"To undo, remove the delete-approval (or archive) reaction before the window ends.",
		"Threads that were archived before you turned Delete on are never deleted by this step.",
	}},
}

// builtinHelpKeys lists builtinHelp's keys for ActionGuide.Help.
func builtinHelpKeys() []string {
	keys := make([]string, 0, len(builtinHelp))
	for _, t := range builtinHelp {
		keys = append(keys, t.Key)
	}
	return keys
}
