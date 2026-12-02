package slack

import (
	"embed"
	"io/fs"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Help images live next to this file (help/*.png) and are embedded, so the
// popovers never load anything from the network. help/README.md explains how
// to add a topic.
//
//go:embed help/*.png
var helpFS embed.FS

// Help topic keys. Steps reference them through SetupStep.Help, Link.Help,
// schema "x-help" and CleanupSetup.Help; TestGuide fails on unknown keys.
const (
	HelpCreateApp     = "create_app"
	HelpInstallApp    = "install_app"
	HelpCopyBotToken  = "copy_bot_token"
	HelpBotScopes     = "bot_scopes"
	HelpUserScopes    = "user_scopes"
	HelpCopyUserToken = "copy_user_token"
	HelpAppToken      = "app_token"
	HelpSocketMode    = "socket_mode"
	HelpInviteBot     = "invite_bot"
	HelpFindAdmin     = "find_admin"

	HelpWorkflowEnable  = "workflow.enable_steps"
	HelpWorkflowNew     = "workflow.new_workflow"
	HelpWorkflowAddStep = "workflow.add_step"
	HelpWorkflowOutputs = "workflow.use_outputs"
	HelpWorkflowPublish = "workflow.publish"
	HelpWorkflowConfirm = "workflow.confirm"
)

// slotHelp is the help topic of one token field ("Where is this?").
func slotHelp(slot string) string { return "token." + slot }

// workflowHelp is the help shown with the Workflow Builder card, in order.
var workflowHelp = []string{HelpWorkflowEnable, HelpWorkflowNew, HelpWorkflowAddStep, HelpWorkflowConfirm, HelpWorkflowOutputs, HelpWorkflowPublish}

// scopeWhy explains every scope ChatKeeper asks for in one plain sentence.
// TestPermissionsCoverManifest fails when a manifest or required scope has no
// entry here, so the summary cannot drift from AppManifest.
var scopeWhy = map[string]string{
	"channels:join":    "Join public channels you choose to watch.",
	"channels:history": "Read the messages of a thread you mark in a public channel, so it can be saved.",
	"channels:read":    "List public channels so you can choose which ones to watch.",
	"groups:history":   "Read the messages of a thread you mark in a private channel the bot was invited to.",
	"groups:read":      "List private channels the bot was invited to.",
	"reactions:read":   "See the reaction (for example ✅) that tells ChatKeeper to save a thread.",
	"files:read":       "Download files and images posted in a saved thread into your archive.",
	"users:read":       "Show people's names instead of ids, and find which Slack app the token belongs to.",
	"emoji:read":       "Show your workspace's custom emoji in the reaction picker.",
	"chat:write":       "Delete ChatKeeper's own messages after archiving, if you turn on cleanup.",
	"reactions:write":  "Add the optional notify reaction (for example inbox_tray) to a message after it is archived.",
}

// cleanupUserScopes are the User Token Scopes the deletion credential needs;
// CleanupSetup's test checks the same list.
// cleanupHelp is the help shown with the deletion credential.
var cleanupHelp = []string{HelpFindAdmin, HelpBotScopes, HelpUserScopes, HelpInstallApp, HelpCopyUserToken, HelpCopyBotToken}

var cleanupUserScopes = []string{"chat:write", "users:read", "channels:history", "groups:history"}

var cleanupUserWhy = map[string]string{
	"chat:write":       "Delete messages as you (an admin or owner), including other people's posts.",
	"users:read":       "Confirm whose token this is before anything is deleted.",
	"channels:history": "Re-read the live thread in public channels to check it matches the archive.",
	"groups:history":   "Re-read the live thread in private channels to check it matches the archive.",
}

const (
	whereBot  = "Bot Token Scopes"
	whereUser = "User Token Scopes"
)

func botPerms(scopes ...string) []pluginapi.Permission {
	out := []pluginapi.Permission{}
	for _, s := range scopes {
		out = append(out, pluginapi.Permission{Name: s, Where: whereBot, Why: scopeWhy[s]})
	}
	return out
}

// Permissions groups every grant by the feature that needs it.
func (Plugin) Permissions() []pluginapi.PermissionGroup {
	user := []pluginapi.Permission{}
	for _, s := range cleanupUserScopes {
		user = append(user, pluginapi.Permission{Name: s, Where: whereUser, Why: cleanupUserWhy[s]})
	}
	user = append(user, pluginapi.Permission{Name: "Workspace Admin or Owner", Where: "Your Slack account", Why: "Slack only lets admins and owners delete other people's messages."})
	return []pluginapi.PermissionGroup{
		{Feature: "Archive threads", Required: true, Summary: "Read-only access to the channels you choose. Included in the app manifest; nothing to add by hand.", Permissions: botPerms(requiredScopes...), Help: []string{HelpCreateApp, HelpInstallApp, HelpCopyBotToken}},
		{Feature: "Instant capture", Summary: "Recommended. Archives the moment someone reacts, on any message. Without it ChatKeeper checks every two minutes.", Permissions: []pluginapi.Permission{
			{Name: AppTokenScope, Where: "App-Level Token", Why: "Open a live connection to Slack so reactions arrive instantly."},
			{Name: "Socket Mode", Where: "Socket Mode page", Why: "Lets that live connection work without a public web address. Already on in the manifest."},
		}, Help: []string{HelpAppToken, HelpSocketMode}},
		{Feature: "Choose public channels", Summary: "Included in the manifest. Lets ChatKeeper join public channels you select.", Permissions: botPerms("channels:join")},
		{Feature: "Custom emoji", Summary: "Optional. Included in the manifest.", Permissions: botPerms("emoji:read")},
		{Feature: "Delete ChatKeeper's own posts", Summary: "Optional cleanup. Uses the bot token; chat:write is included in the manifest.", Permissions: botPerms("chat:write"), Help: []string{HelpBotScopes, HelpInstallApp}},
		{Feature: "Notify by reaction", Summary: "Optional. The built-in workflow can add an emoji to an archived message. Included in the manifest; reinstall the app if you added it later.", Permissions: botPerms("reactions:write"), Help: []string{HelpBotScopes, HelpInstallApp}},
		{Feature: "Workflow steps", Summary: "Optional. Adds ChatKeeper steps to Slack Workflow Builder (paid plans). The Slack Workflow Builder card on Settings shows the lines to add to your app and says when the steps are ready.", Permissions: []pluginapi.Permission{
			{Name: "function_executed", Where: "Event Subscriptions (bot events)", Why: "Receive each workflow step run over the live connection."},
			{Name: "Interactivity", Where: "Interactivity & Shortcuts", Why: "Receive the Confirm and Cancel clicks on ChatKeeper's confirmation messages."},
			{Name: "chat:write", Where: whereBot, Why: scopeWhy["chat:write"] + " Also sends the person running a step a confirmation message."},
			{Name: "channels:read", Where: whereBot, Why: "Check that the person who confirms is a member of the thread's public channel."},
			{Name: "groups:read", Where: whereBot, Why: "Check that the person who confirms is a member of the thread's private channel."},
		}, Help: []string{HelpWorkflowEnable, HelpWorkflowConfirm}},
		{Feature: "Delete other people's posts", Summary: "Optional cleanup. Needs a User OAuth Token (xoxp-) from a workspace admin or owner. Included in the manifest: one install gives both tokens. A regular member can delete only their own messages.", Permissions: user, Help: []string{HelpFindAdmin, HelpUserScopes, HelpInstallApp, HelpCopyUserToken}},
	}
}

// HelpAssets serves the embedded help images.
func (Plugin) HelpAssets() fs.FS {
	sub, _ := fs.Sub(helpFS, "help")
	return sub
}

// HelpTopics is the "?" help for every action done on Slack's own pages.
// Labels in ** match Slack's UI exactly.
func (Plugin) HelpTopics() []pluginapi.HelpTopic {
	topics := []pluginapi.HelpTopic{
		{Key: HelpCreateApp, Title: "Create the Slack app from the manifest", Image: "create_app.png",
			Alt:  "Slack's Create from a manifest dialog with the manifest editor (1) and the Workspace picker (2) highlighted.",
			More: []pluginapi.HelpImage{{Image: "create_app_choose.png", Alt: "Slack's Create new app chooser with Paste a manifest highlighted."}},
			Steps: []string{
				"Click **Create Slack app** here. A Slack tab opens. If Slack asks you to sign in, sign in to the workspace you want to archive, then click the button here again.",
				"If Slack shows **Create from a manifest** with ChatKeeper's manifest already in the editor, go to the next step. If it shows **Create new app** instead, click **Paste a manifest**, then **Continue**; click **YAML** above the editor, select everything in it and paste the manifest you copy from this page (**App manifest (YAML)**, under **Having trouble?**).",
				"Under **Workspace**, open **Select a workspace** and choose your workspace.",
				"Click **Next**. Slack shows a summary of the permissions (step 2 of 2).",
				"Click **Create**. Slack opens your new app's **Basic Information** page. Keep that tab open for the next steps.",
			},
			Mistakes: []string{
				"Pasting YAML while the **JSON** tab is selected: click **YAML** first, or Slack reports a syntax error.",
				"Keeping Slack's **Demo App** sample: replace all of it with ChatKeeper's manifest.",
				"Wrong workspace: ChatKeeper archives only the workspace you pick here, and it can't be changed later. Create the app again in the right one.",
			}},
		{Key: HelpInstallApp, Title: "Install (or reinstall) the app to your workspace", Image: "install_app.png",
			Alt: "Slack's Installed App Settings page with the green Reinstall to Your Workspace button highlighted.",
			Steps: []string{
				"In your app's settings, click **Install App** in the left menu (under **Settings**). The page is called **Installed App Settings**.",
				"Click the green **Install to** <your workspace> button. If the app is already installed, the button says **Reinstall to** <your workspace>; click it after changing scopes.",
				"Slack shows what the app may do. Click **Allow**.",
				"Open **OAuth & Permissions**. One install gives both **User OAuth Token** and **Bot User OAuth Token** under **OAuth Tokens**. Click **Copy** next to each and paste it into ChatKeeper. Any field takes any token.",
			},
			Mistakes: []string{
				"**Request to Install** instead of Install: your workspace requires admin approval. Send the request and wait for an admin to approve it.",
				"After adding scopes you must reinstall; old tokens keep the old permissions until you do.",
			}},
		{Key: HelpCopyBotToken, Title: "Copy the Bot User OAuth Token (xoxb-)", Image: "copy_bot_token.png",
			Alt: "The Bot User OAuth Token field and its Copy button highlighted on Slack's Installed App Settings page, below the User OAuth Token.",
			Steps: []string{
				"Open **Install App** (or **OAuth & Permissions**) in the left menu of your app's settings.",
				"Find **OAuth Tokens** and the field labelled **Bot User OAuth Token**. It starts with xoxb-; the User OAuth Token above it starts with xoxp-.",
				"Click **Copy** next to it. The token starts with **xoxb-**.",
				"Come back to ChatKeeper and paste it. It is checked as soon as you paste; a token pasted in the wrong field moves to the right one.",
			},
			Mistakes: []string{
				"Do not paste the Client Secret or Signing Secret from **Basic Information**: they are not tokens.",
				"No tokens shown: the app is not installed yet. Click **Install to** <your workspace> first.",
			}},
		{Key: HelpBotScopes, Title: "Add Bot Token Scopes", Image: "bot_scopes.png",
			Alt: "The Bot Token Scopes table on Slack's OAuth & Permissions page with the Add an OAuth Scope button highlighted.",
			Steps: []string{
				"In your app's settings, click **OAuth & Permissions** in the left menu.",
				"Scroll down to **Scopes**, then **Bot Token Scopes**.",
				"Click **Add an OAuth Scope**, type the scope name (for example chat:write) and pick it from the list. Repeat for each missing scope.",
				"Scroll to the top: a yellow banner asks you to reinstall. Click **reinstall your app**, then **Allow**.",
				"Come back here and click **Test connection** again.",
			},
			Mistakes: []string{
				"Adding them under **User Token Scopes** by mistake: bot permissions go under **Bot Token Scopes**.",
				"Forgetting to reinstall: new scopes only take effect after reinstalling.",
			}},
		{Key: HelpUserScopes, Title: "Add User Token Scopes (only to delete other people's posts)", Image: "user_scopes.png",
			Alt: "The User Token Scopes table on Slack's OAuth & Permissions page with the Add an OAuth Scope button highlighted.",
			Steps: []string{
				"The manifest already includes these user scopes. For an older app, add any missing scopes below. Sign in as an **Admin** or **Owner** to delete everyone’s messages; members can delete only their own.",
				"In your app's settings, click **OAuth & Permissions** in the left menu.",
				"Scroll to **Scopes**, then **User Token Scopes** (below Bot Token Scopes).",
				"Click **Add an OAuth Scope** and add each of: **chat:write**, **users:read**, **channels:history**, **groups:history**.",
				"Scroll to the top and click **reinstall your app** (or **Install App** > **Reinstall to** <your workspace>), then **Allow**.",
			},
			Mistakes: []string{
				"Adding them to **Bot Token Scopes**: a bot token can only delete ChatKeeper's own posts.",
				"Installing as a regular member: the token can then only delete your own messages.",
			}},
		{Key: HelpCopyUserToken, Title: "Copy your User OAuth Token (xoxp-)", Image: "copy_user_token.png",
			Alt: "The User OAuth Token field (xoxp-) highlighted above the Bot User OAuth Token (xoxb-) on Slack's Installed App Settings page.",
			Steps: []string{
				"After reinstalling with User Token Scopes, open **OAuth & Permissions** (or **Install App**).",
				"Under **OAuth Tokens** there are now two tokens. Use the top one, labelled **User OAuth Token**.",
				"Click **Copy** next to **User OAuth Token**. It starts with **xoxp-**.",
				"Paste it into ChatKeeper; it is checked as soon as you paste. To replace it later, use Settings.",
			},
			Mistakes: []string{
				"Copying the **Bot User OAuth Token** (xoxb-): it can only delete ChatKeeper's own posts. For other people's posts it must start with xoxp-.",
				"No User OAuth Token shown: add User Token Scopes first and reinstall the app.",
			}},
		{Key: HelpAppToken, Title: "Generate the app-level token (xapp-)", Image: "app_token.png",
			Alt:  "The App-Level Tokens section of Slack's Basic Information page with the Generate Token and Scopes button highlighted.",
			More: []pluginapi.HelpImage{{Image: "app_token_dialog.png", Alt: "Slack's Generate an app-level token dialog with the Token Name field (1) and the Add Scope button (2) highlighted."}},
			Steps: []string{
				"Click **Open Basic Information** here (or **Basic Information** in the left menu of your app's settings).",
				"Scroll down past **App Credentials** to **App-Level Tokens**. Click **Generate Token and Scopes** (the last button in that section, below **Token rotation**).",
				"In **Generate an app-level token**, type chatkeeper into **Token Name**.",
				"Click **Add Scope** and choose **connections:write**. It is the only scope needed.",
				"Click **Generate**. Click **Copy** next to the token (it starts with **xapp-**), then **Done**.",
				"Paste it into ChatKeeper under **App-Level Token**. It is checked as soon as you paste.",
			},
			Mistakes: []string{
				"Pasting the bot token (xoxb-) here: the app-level token starts with xapp-.",
				"A token from a different Slack app: generate it inside the same app you installed.",
				"Leave **Token rotation** off; ChatKeeper needs a token that does not expire.",
			}},
		{Key: HelpSocketMode, Title: "Turn on Socket Mode", Image: "socket_mode.png",
			Alt:  "Slack's Socket Mode page with the Enable Socket Mode switch (on, green) highlighted.",
			More: []pluginapi.HelpImage{{Image: "event_subscriptions.png", Alt: "Slack's Event Subscriptions page: Subscribe to bot events lists reaction_added, reaction_removed, message.channels and message.groups."}},
			Steps: []string{
				"Click **Open Socket Mode** here (or **Socket Mode** in the left menu of your app's settings).",
				"Check that **Enable Socket Mode** is switched on (green). The manifest turns it on already, so usually there is nothing to do.",
				"If it is off, switch it on. Nothing else on that page needs changing.",
				"Optional check: **Event Subscriptions** > **Subscribe to bot events** (click to expand) lists **reaction_added**, **reaction_removed**, **message.channels** and **message.groups**. The manifest adds them; if one is missing click **Add Bot User Event**, add it, **Save Changes**, then reinstall.",
			},
			Mistakes: []string{
				"Socket Mode off: Test connection fails and ChatKeeper falls back to checking every two minutes.",
			}},
		{Key: slotHelp("cleanup_token"), Title: "Where is the User OAuth Token?", Image: "copy_user_token.png",
			Alt: "The User OAuth Token field (xoxp-) highlighted above the Bot User OAuth Token (xoxb-) on Slack's Installed App Settings page.",
			Steps: []string{
				"In Slack's settings for the ChatKeeper app, click **OAuth & Permissions** in the left menu.",
				"Under **OAuth Tokens**, find **User OAuth Token**. It is the first one and starts with xoxp-.",
				"Click **Copy** next to it, come back and paste.",
			},
			Mistakes: []string{
				"No tokens shown: the app is not installed yet. Click **Install to** <your workspace>, then **Allow**.",
				"It deletes as you. Slack only lets admins and owners delete other people's messages.",
			}},
		{Key: slotHelp("bot_token"), Title: "Where is the Bot User OAuth Token?", Image: "copy_bot_token.png",
			Alt: "The Bot User OAuth Token field and its Copy button highlighted on Slack's Installed App Settings page, below the User OAuth Token.",
			Steps: []string{
				"In Slack's settings for the ChatKeeper app, click **OAuth & Permissions** in the left menu.",
				"Under **OAuth Tokens**, find **Bot User OAuth Token**. It is the second one and starts with xoxb-.",
				"Click **Copy** next to it, come back and paste.",
			},
			Mistakes: []string{
				"No tokens shown: the app is not installed yet. Click **Install to** <your workspace>, then **Allow**.",
				"The Client Secret and Signing Secret on **Basic Information** are not tokens.",
			}},
		{Key: slotHelp("app_token"), Title: "Where is the App-Level Token?", Image: "app_token.png",
			Alt:  "The App-Level Tokens section of Slack's Basic Information page with the Generate Token and Scopes button highlighted.",
			More: []pluginapi.HelpImage{{Image: "app_token_dialog.png", Alt: "Slack's Generate an app-level token dialog with the Token Name field (1) and the Add Scope button (2) highlighted."}},
			Steps: []string{
				"In Slack's settings for the ChatKeeper app, open **Basic Information** and scroll down to **App-Level Tokens**.",
				"Click **Generate Token and Scopes**. Type chatkeeper as the name, click **Add Scope** and choose **connections:write**.",
				"Click **Generate**, then **Copy**, come back and paste. It starts with xapp-.",
			},
			Mistakes: []string{
				"This token is optional. Without it ChatKeeper still works and checks every 2 minutes.",
				"Generate it inside the same Slack app the other two tokens come from.",
			}},
		{Key: HelpInviteBot, Title: "Invite the bot to a channel", Image: "invite_bot.png", Illustration: true,
			Alt: "Illustration: a Slack channel message box with /invite @ChatKeeper typed in.",
			Steps: []string{
				"In Slack, open the channel you want to archive.",
				"In the message box type **/invite @ChatKeeper** and press Enter (pick ChatKeeper from the list that appears).",
				"Slack posts that ChatKeeper joined the channel. Private channels work the same way.",
				"Come back here and refresh this page; the channel is now listed.",
			},
			Mistakes: []string{
				"The bot is named after the app's **display name**; if you renamed the app, invite that name.",
			}},
		{Key: HelpFindAdmin, Title: "Find a workspace admin or owner", Image: "find_admin.png", Illustration: true,
			Alt: "Illustration: a member's Slack profile showing the Workspace Admin label.",
			Steps: []string{
				"In Slack, click your workspace name at the top left, then **Tools & settings** > **Manage members** (on some plans: **Settings & administration** > **Manage members**).",
				"The **Account type** column shows who is a **Workspace Owner**, **Workspace Primary Owner** or **Workspace Admin**.",
				"Ask one of them to do the User Token Scopes and install steps, or to make you an admin.",
				"Without access to that page: open someone's profile; admins and owners show the label **Workspace Admin** or **Workspace Owner**.",
			},
			Mistakes: []string{
				"A **Channel Manager** is not a workspace admin; their token cannot delete other people's posts.",
			}},
		{Key: HelpWorkflowEnable, Title: "Add the workflow steps to your Slack app", Image: "workflow_manifest.png", Illustration: true,
			Alt: "Illustration: Slack's App Manifest page with the manifest editor (1) and the Save Changes button (2) highlighted.",
			Steps: []string{
				"Open **api.slack.com/apps** and choose your ChatKeeper app.",
				"Click **App Manifest** in the left menu and add the lines ChatKeeper shows under **Update the app in Slack** (or paste its full App Manifest over everything).",
				"Click **Save Changes**, then **Install App** > **Reinstall to Workspace** > **Allow**. Back in ChatKeeper click **I saved the changes and reinstalled**.",
				"Check **Event Subscriptions**: **function_executed** is listed under bot events, and **Socket Mode** is on.",
			},
			Mistakes: []string{
				"Workflow steps need a paid Slack plan: on the Free plan Slack rejects a manifest with **functions**.",
				"Steps run only while ChatKeeper is running with its app-level token (xapp-).",
			}},
		{Key: HelpWorkflowNew, Title: "Start a workflow from an emoji reaction", Image: "workflow_new.png", Illustration: true,
			Alt: "Illustration: Workflow Builder's Choose an event list with When an emoji reaction is used (1) and the Save button (2) highlighted.",
			Steps: []string{
				"In Slack click **Agents & tools** > **Workflows** > **New**. The builder opens at once. If ChatKeeper's steps are missing after you reinstalled the app, reload the Slack tab.",
				"Click **Choose an event** > **When an emoji reaction is used**.",
				"Pick the channel ChatKeeper captures and the emoji (for example **:tv:**), then **Save**.",
			}},
		{Key: HelpWorkflowAddStep, Title: "Add a ChatKeeper step", Image: "workflow_add_step.png", Illustration: true,
			Alt: "Illustration: the Steps panel with ChatKeeper's Export thread step (1), its Message link set to Link to the message that was reacted to (2) and Person running the workflow set to User who reacted to the message (3).",
			Steps: []string{
				"Click **Add steps** and search **ChatKeeper** (listed under **Custom** or **Steps from apps**).",
				"Choose the step, for example **Export thread**.",
				"In **Message link** click **{} Insert a variable** and choose **Link to the message that was reacted to**.",
				"In **Person running the workflow** insert **User who reacted to the message**. Click **Save**.",
			},
			Mistakes: []string{
				"Leaving **Person running the workflow** empty: ChatKeeper has no one to ask, so the step fails.",
			}},
		{Key: HelpWorkflowConfirm, Title: "Confirm a ChatKeeper step in Slack", Image: "workflow_confirm.png", Illustration: true,
			Alt: "Illustration: a direct message from ChatKeeper asking to confirm a workflow step, with the Confirm button highlighted.",
			Steps: []string{
				"When the workflow runs, the person in **Person running the workflow** gets a direct message from **ChatKeeper**.",
				"Click **Confirm** (or **Delete thread** for a delete) within 10 minutes. Click **Cancel** if you did not start this workflow.",
				"ChatKeeper checks that you are a member of the thread's channel, then runs the step. The workflow continues by itself.",
				"Your click also approves this workflow run's other ChatKeeper steps in the same channel for 24 hours. Deleting always asks again.",
			},
			Mistakes: []string{
				"Someone else clicking the buttons: only the person named in the step can confirm.",
				"Not a member of the channel: join it first, or ChatKeeper refuses to share or delete its threads.",
			}},
		{Key: HelpWorkflowOutputs, Title: "Use ChatKeeper outputs in the next step", Image: "workflow_outputs.png", Illustration: true,
			Alt: "Illustration: Google Sheets Add a spreadsheet row with the Insert a variable menu listing ChatKeeper's outputs such as Title and Thread link.",
			Steps: []string{
				"Add the next step, for example Google Sheets **Add a spreadsheet row** or **Send a message to a channel**.",
				"In any text field click **{} Insert a variable** and pick a ChatKeeper output, for example **Thread Markdown**, **Title**, **Thread link** or **Message count**.",
				"For long threads, also insert **Full JSON link**: text outputs keep the first messages when **Truncated** is true.",
			}},
		{Key: HelpWorkflowPublish, Title: "Publish and test", Image: "workflow_publish.png", Illustration: true,
			Alt: "Illustration: the workflow's Publish button (1) and its Activity list with a completed Export thread step (2).",
			Steps: []string{
				"Click **Finish Up**, then **Publish**. React with the emoji on a message in that channel.",
				"Open your direct messages with **ChatKeeper** and click **Confirm**. The step waits for this click; nothing is shared or deleted before it. The first step asks once, and the search step asks once more.",
				"Open the workflow > **Activity** to see each step. A ChatKeeper error message says what to fix.",
			}},
	}
	return topics
}
