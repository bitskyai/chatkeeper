# Slack setup: permissions and step-by-step help

<!-- Generated from internal/plugins/slack/guide.go by TestSetupHelpDoc; do not edit. -->

The three setup screens are **Connect Slack**, **Your rule**, and **Try it**. Your rule is a sentence describing who can react, the channels, where the thread is saved and deletion after **one minute**. Save, thread file, 📥 mark and Delete start on. Choose Save only on Your rule, or turn Delete off later on the Workflow page, where every step has its own switch. The folder is changed on Settings, under Folder; Workflow Builder steps are the Slack Workflow Builder card on Settings (see [slack-workflow-steps.md](slack-workflow-steps.md)). Existing YAML schedules remain supported and can be stopped from Workflow.

The setup wizard shows the same content: the permission summary on its first step and in Settings, and each topic below behind a **?** next to the matching button or field.

## What ChatKeeper needs from Slack

### Archive threads (Required)

Read-only access to the channels you choose. Included in the app manifest; nothing to add by hand.

| Permission | Where | Why |
| --- | --- | --- |
| `channels:history` | Bot Token Scopes | Read the messages of a thread you mark in a public channel, so it can be saved. |
| `channels:read` | Bot Token Scopes | List public channels so you can choose which ones to watch. |
| `groups:history` | Bot Token Scopes | Read the messages of a thread you mark in a private channel the bot was invited to. |
| `groups:read` | Bot Token Scopes | List private channels the bot was invited to. |
| `reactions:read` | Bot Token Scopes | See the reaction (for example ✅) that tells ChatKeeper to save a thread. |
| `files:read` | Bot Token Scopes | Download files and images posted in a saved thread into your archive. |
| `users:read` | Bot Token Scopes | Show people's names instead of ids, and find which Slack app the token belongs to. |

### Instant capture (Optional)

Recommended. Archives the moment someone reacts, on any message. Without it ChatKeeper checks every two minutes.

| Permission | Where | Why |
| --- | --- | --- |
| `connections:write` | App-Level Token | Open a live connection to Slack so reactions arrive instantly. |
| `Socket Mode` | Socket Mode page | Lets that live connection work without a public web address. Already on in the manifest. |

### Choose public channels (Optional)

Included in the manifest. Lets ChatKeeper join public channels you select.

| Permission | Where | Why |
| --- | --- | --- |
| `channels:join` | Bot Token Scopes | Join public channels you choose to watch. |

### Custom emoji (Optional)

Optional. Included in the manifest.

| Permission | Where | Why |
| --- | --- | --- |
| `emoji:read` | Bot Token Scopes | Show your workspace's custom emoji in the reaction picker. |

### Delete ChatKeeper's own posts (Optional)

Optional cleanup. Uses the bot token; chat:write is included in the manifest.

| Permission | Where | Why |
| --- | --- | --- |
| `chat:write` | Bot Token Scopes | Delete ChatKeeper's own messages after archiving, if you turn on cleanup. |

### Notify by reaction (Optional)

Optional. The built-in workflow can add an emoji to an archived message. Included in the manifest; reinstall the app if you added it later.

| Permission | Where | Why |
| --- | --- | --- |
| `reactions:write` | Bot Token Scopes | Add the optional notify reaction (for example inbox_tray) to a message after it is archived. |

### Workflow steps (Optional)

Optional. Adds ChatKeeper steps to Slack Workflow Builder (paid plans). The Slack Workflow Builder card on Settings shows the lines to add to your app and says when the steps are ready.

| Permission | Where | Why |
| --- | --- | --- |
| `function_executed` | Event Subscriptions (bot events) | Receive each workflow step run over the live connection. |
| `Interactivity` | Interactivity & Shortcuts | Receive the Confirm and Cancel clicks on ChatKeeper's confirmation messages. |
| `chat:write` | Bot Token Scopes | Delete ChatKeeper's own messages after archiving, if you turn on cleanup. Also sends the person running a step a confirmation message. |
| `channels:read` | Bot Token Scopes | Check that the person who confirms is a member of the thread's public channel. |
| `groups:read` | Bot Token Scopes | Check that the person who confirms is a member of the thread's private channel. |

### Delete other people's posts (Optional)

Optional cleanup. Needs a User OAuth Token (xoxp-) from a workspace admin or owner. Included in the manifest: one install gives both tokens. A regular member can delete only their own messages.

| Permission | Where | Why |
| --- | --- | --- |
| `chat:write` | User Token Scopes | Delete messages as you (an admin or owner), including other people's posts. |
| `users:read` | User Token Scopes | Confirm whose token this is before anything is deleted. |
| `channels:history` | User Token Scopes | Re-read the live thread in public channels to check it matches the archive. |
| `groups:history` | User Token Scopes | Re-read the live thread in private channels to check it matches the archive. |
| `Workspace Admin or Owner` | Your Slack account | Slack only lets admins and owners delete other people's messages. |

## Step-by-step help

### Create the Slack app from the manifest

1. Click **Create Slack app** here. A Slack tab opens. If Slack asks you to sign in, sign in to the workspace you want to archive, then click the button here again.
2. If Slack shows **Create from a manifest** with ChatKeeper's manifest already in the editor, go to the next step. If it shows **Create new app** instead, click **Paste a manifest**, then **Continue**; click **YAML** above the editor, select everything in it and paste the manifest you copy from this page (**App manifest (YAML)**, under **Having trouble?**).
3. Under **Workspace**, open **Select a workspace** and choose your workspace.
4. Click **Next**. Slack shows a summary of the permissions (step 2 of 2).
5. Click **Create**. Slack opens your new app's **Basic Information** page. Keep that tab open for the next steps.

Common mistakes:

- Pasting YAML while the **JSON** tab is selected: click **YAML** first, or Slack reports a syntax error.
- Keeping Slack's **Demo App** sample: replace all of it with ChatKeeper's manifest.
- Wrong workspace: ChatKeeper archives only the workspace you pick here, and it can't be changed later. Create the app again in the right one.

![Slack's Create from a manifest dialog with the manifest editor (1) and the Workspace picker (2) highlighted.](../internal/plugins/slack/help/create_app.png)

![Slack's Create new app chooser with Paste a manifest highlighted.](../internal/plugins/slack/help/create_app_choose.png)

### Install (or reinstall) the app to your workspace

1. In your app's settings, click **Install App** in the left menu (under **Settings**). The page is called **Installed App Settings**.
2. Click the green **Install to** &lt;your workspace> button. If the app is already installed, the button says **Reinstall to** &lt;your workspace>; click it after changing scopes.
3. Slack shows what the app may do. Click **Allow**.
4. Open **OAuth & Permissions**. One install gives both **User OAuth Token** and **Bot User OAuth Token** under **OAuth Tokens**. Click **Copy** next to each and paste it into ChatKeeper. Any field takes any token.

Common mistakes:

- **Request to Install** instead of Install: your workspace requires admin approval. Send the request and wait for an admin to approve it.
- After adding scopes you must reinstall; old tokens keep the old permissions until you do.

![Slack's Installed App Settings page with the green Reinstall to Your Workspace button highlighted.](../internal/plugins/slack/help/install_app.png)

### Copy the Bot User OAuth Token (xoxb-)

1. Open **Install App** (or **OAuth & Permissions**) in the left menu of your app's settings.
2. Find **OAuth Tokens** and the field labelled **Bot User OAuth Token**. It starts with xoxb-; the User OAuth Token above it starts with xoxp-.
3. Click **Copy** next to it. The token starts with **xoxb-**.
4. Come back to ChatKeeper and paste it. It is checked as soon as you paste; a token pasted in the wrong field moves to the right one.

Common mistakes:

- Do not paste the Client Secret or Signing Secret from **Basic Information**: they are not tokens.
- No tokens shown: the app is not installed yet. Click **Install to** &lt;your workspace> first.

![The Bot User OAuth Token field and its Copy button highlighted on Slack's Installed App Settings page, below the User OAuth Token.](../internal/plugins/slack/help/copy_bot_token.png)

### Add Bot Token Scopes

1. In your app's settings, click **OAuth & Permissions** in the left menu.
2. Scroll down to **Scopes**, then **Bot Token Scopes**.
3. Click **Add an OAuth Scope**, type the scope name (for example chat:write) and pick it from the list. Repeat for each missing scope.
4. Scroll to the top: a yellow banner asks you to reinstall. Click **reinstall your app**, then **Allow**.
5. Come back here and click **Test connection** again.

Common mistakes:

- Adding them under **User Token Scopes** by mistake: bot permissions go under **Bot Token Scopes**.
- Forgetting to reinstall: new scopes only take effect after reinstalling.

![The Bot Token Scopes table on Slack's OAuth & Permissions page with the Add an OAuth Scope button highlighted.](../internal/plugins/slack/help/bot_scopes.png)

### Add User Token Scopes (only to delete other people's posts)

1. The manifest already includes these user scopes. For an older app, add any missing scopes below. Sign in as an **Admin** or **Owner** to delete everyone’s messages; members can delete only their own.
2. In your app's settings, click **OAuth & Permissions** in the left menu.
3. Scroll to **Scopes**, then **User Token Scopes** (below Bot Token Scopes).
4. Click **Add an OAuth Scope** and add each of: **chat:write**, **users:read**, **channels:history**, **groups:history**.
5. Scroll to the top and click **reinstall your app** (or **Install App** > **Reinstall to** &lt;your workspace>), then **Allow**.

Common mistakes:

- Adding them to **Bot Token Scopes**: a bot token can only delete ChatKeeper's own posts.
- Installing as a regular member: the token can then only delete your own messages.

![The User Token Scopes table on Slack's OAuth & Permissions page with the Add an OAuth Scope button highlighted.](../internal/plugins/slack/help/user_scopes.png)

### Copy your User OAuth Token (xoxp-)

1. After reinstalling with User Token Scopes, open **OAuth & Permissions** (or **Install App**).
2. Under **OAuth Tokens** there are now two tokens. Use the top one, labelled **User OAuth Token**.
3. Click **Copy** next to **User OAuth Token**. It starts with **xoxp-**.
4. Paste it into ChatKeeper; it is checked as soon as you paste. To replace it later, use Settings.

Common mistakes:

- Copying the **Bot User OAuth Token** (xoxb-): it can only delete ChatKeeper's own posts. For other people's posts it must start with xoxp-.
- No User OAuth Token shown: add User Token Scopes first and reinstall the app.

![The User OAuth Token field (xoxp-) highlighted above the Bot User OAuth Token (xoxb-) on Slack's Installed App Settings page.](../internal/plugins/slack/help/copy_user_token.png)

### Generate the app-level token (xapp-)

1. Click **Open Basic Information** here (or **Basic Information** in the left menu of your app's settings).
2. Scroll down past **App Credentials** to **App-Level Tokens**. Click **Generate Token and Scopes** (the last button in that section, below **Token rotation**).
3. In **Generate an app-level token**, type chatkeeper into **Token Name**.
4. Click **Add Scope** and choose **connections:write**. It is the only scope needed.
5. Click **Generate**. Click **Copy** next to the token (it starts with **xapp-**), then **Done**.
6. Paste it into ChatKeeper under **App-Level Token**. It is checked as soon as you paste.

Common mistakes:

- Pasting the bot token (xoxb-) here: the app-level token starts with xapp-.
- A token from a different Slack app: generate it inside the same app you installed.
- Leave **Token rotation** off; ChatKeeper needs a token that does not expire.

![The App-Level Tokens section of Slack's Basic Information page with the Generate Token and Scopes button highlighted.](../internal/plugins/slack/help/app_token.png)

![Slack's Generate an app-level token dialog with the Token Name field (1) and the Add Scope button (2) highlighted.](../internal/plugins/slack/help/app_token_dialog.png)

### Turn on Socket Mode

1. Click **Open Socket Mode** here (or **Socket Mode** in the left menu of your app's settings).
2. Check that **Enable Socket Mode** is switched on (green). The manifest turns it on already, so usually there is nothing to do.
3. If it is off, switch it on. Nothing else on that page needs changing.
4. Optional check: **Event Subscriptions** > **Subscribe to bot events** (click to expand) lists **reaction_added**, **reaction_removed**, **message.channels** and **message.groups**. The manifest adds them; if one is missing click **Add Bot User Event**, add it, **Save Changes**, then reinstall.

Common mistakes:

- Socket Mode off: Test connection fails and ChatKeeper falls back to checking every two minutes.

![Slack's Socket Mode page with the Enable Socket Mode switch (on, green) highlighted.](../internal/plugins/slack/help/socket_mode.png)

![Slack's Event Subscriptions page: Subscribe to bot events lists reaction_added, reaction_removed, message.channels and message.groups.](../internal/plugins/slack/help/event_subscriptions.png)

### Where is the User OAuth Token?

1. In Slack's settings for the ChatKeeper app, click **OAuth & Permissions** in the left menu.
2. Under **OAuth Tokens**, find **User OAuth Token**. It is the first one and starts with xoxp-.
3. Click **Copy** next to it, come back and paste.

Common mistakes:

- No tokens shown: the app is not installed yet. Click **Install to** &lt;your workspace>, then **Allow**.
- It deletes as you. Slack only lets admins and owners delete other people's messages.

![The User OAuth Token field (xoxp-) highlighted above the Bot User OAuth Token (xoxb-) on Slack's Installed App Settings page.](../internal/plugins/slack/help/copy_user_token.png)

### Where is the Bot User OAuth Token?

1. In Slack's settings for the ChatKeeper app, click **OAuth & Permissions** in the left menu.
2. Under **OAuth Tokens**, find **Bot User OAuth Token**. It is the second one and starts with xoxb-.
3. Click **Copy** next to it, come back and paste.

Common mistakes:

- No tokens shown: the app is not installed yet. Click **Install to** &lt;your workspace>, then **Allow**.
- The Client Secret and Signing Secret on **Basic Information** are not tokens.

![The Bot User OAuth Token field and its Copy button highlighted on Slack's Installed App Settings page, below the User OAuth Token.](../internal/plugins/slack/help/copy_bot_token.png)

### Where is the App-Level Token?

1. In Slack's settings for the ChatKeeper app, open **Basic Information** and scroll down to **App-Level Tokens**.
2. Click **Generate Token and Scopes**. Type chatkeeper as the name, click **Add Scope** and choose **connections:write**.
3. Click **Generate**, then **Copy**, come back and paste. It starts with xapp-.

Common mistakes:

- This token is optional. Without it ChatKeeper still works and checks every 2 minutes.
- Generate it inside the same Slack app the other two tokens come from.

![The App-Level Tokens section of Slack's Basic Information page with the Generate Token and Scopes button highlighted.](../internal/plugins/slack/help/app_token.png)

![Slack's Generate an app-level token dialog with the Token Name field (1) and the Add Scope button (2) highlighted.](../internal/plugins/slack/help/app_token_dialog.png)

### Invite the bot to a channel

1. In Slack, open the channel you want to archive.
2. In the message box type **/invite @ChatKeeper** and press Enter (pick ChatKeeper from the list that appears).
3. Slack posts that ChatKeeper joined the channel. Private channels work the same way.
4. Come back here and refresh this page; the channel is now listed.

Common mistakes:

- The bot is named after the app's **display name**; if you renamed the app, invite that name.

![Illustration: a Slack channel message box with /invite @ChatKeeper typed in. (illustration)](../internal/plugins/slack/help/invite_bot.png)

### Find a workspace admin or owner

1. In Slack, click your workspace name at the top left, then **Tools & settings** > **Manage members** (on some plans: **Settings & administration** > **Manage members**).
2. The **Account type** column shows who is a **Workspace Owner**, **Workspace Primary Owner** or **Workspace Admin**.
3. Ask one of them to do the User Token Scopes and install steps, or to make you an admin.
4. Without access to that page: open someone's profile; admins and owners show the label **Workspace Admin** or **Workspace Owner**.

Common mistakes:

- A **Channel Manager** is not a workspace admin; their token cannot delete other people's posts.

![Illustration: a member's Slack profile showing the Workspace Admin label. (illustration)](../internal/plugins/slack/help/find_admin.png)

### Add the workflow steps to your Slack app

1. Open **api.slack.com/apps** and choose your ChatKeeper app.
2. Click **App Manifest** in the left menu and add the lines ChatKeeper shows under **Update the app in Slack** (or paste its full App Manifest over everything).
3. Click **Save Changes**, then **Install App** > **Reinstall to Workspace** > **Allow**. Back in ChatKeeper click **I saved the changes and reinstalled**.
4. Check **Event Subscriptions**: **function_executed** is listed under bot events, and **Socket Mode** is on.

Common mistakes:

- Workflow steps need a paid Slack plan: on the Free plan Slack rejects a manifest with **functions**.
- Steps run only while ChatKeeper is running with its app-level token (xapp-).

![Illustration: Slack's App Manifest page with the manifest editor (1) and the Save Changes button (2) highlighted. (illustration)](../internal/plugins/slack/help/workflow_manifest.png)

### Start a workflow from an emoji reaction

1. In Slack click **Agents & tools** > **Workflows** > **New**. The builder opens at once. If ChatKeeper's steps are missing after you reinstalled the app, reload the Slack tab.
2. Click **Choose an event** > **When an emoji reaction is used**.
3. Pick the channel ChatKeeper captures and the emoji (for example **:tv:**), then **Save**.

![Illustration: Workflow Builder's Choose an event list with When an emoji reaction is used (1) and the Save button (2) highlighted. (illustration)](../internal/plugins/slack/help/workflow_new.png)

### Add a ChatKeeper step

1. Click **Add steps** and search **ChatKeeper** (listed under **Custom** or **Steps from apps**).
2. Choose the step, for example **Export thread**.
3. In **Message link** click **{} Insert a variable** and choose **Link to the message that was reacted to**.
4. In **Person running the workflow** insert **User who reacted to the message**. Click **Save**.

Common mistakes:

- Leaving **Person running the workflow** empty: ChatKeeper has no one to ask, so the step fails.

![Illustration: the Steps panel with ChatKeeper's Export thread step (1), its Message link set to Link to the message that was reacted to (2) and Person running the workflow set to User who reacted to the message (3). (illustration)](../internal/plugins/slack/help/workflow_add_step.png)

### Confirm a ChatKeeper step in Slack

1. When the workflow runs, the person in **Person running the workflow** gets a direct message from **ChatKeeper**.
2. Click **Confirm** (or **Delete thread** for a delete) within 10 minutes. Click **Cancel** if you did not start this workflow.
3. ChatKeeper checks that you are a member of the thread's channel, then runs the step. The workflow continues by itself.
4. Your click also approves this workflow run's other ChatKeeper steps in the same channel for 24 hours. Deleting always asks again.

Common mistakes:

- Someone else clicking the buttons: only the person named in the step can confirm.
- Not a member of the channel: join it first, or ChatKeeper refuses to share or delete its threads.

![Illustration: a direct message from ChatKeeper asking to confirm a workflow step, with the Confirm button highlighted. (illustration)](../internal/plugins/slack/help/workflow_confirm.png)

### Use ChatKeeper outputs in the next step

1. Add the next step, for example Google Sheets **Add a spreadsheet row** or **Send a message to a channel**.
2. In any text field click **{} Insert a variable** and pick a ChatKeeper output, for example **Thread Markdown**, **Title**, **Thread link** or **Message count**.
3. For long threads, also insert **Full JSON link**: text outputs keep the first messages when **Truncated** is true.

![Illustration: Google Sheets Add a spreadsheet row with the Insert a variable menu listing ChatKeeper's outputs such as Title and Thread link. (illustration)](../internal/plugins/slack/help/workflow_outputs.png)

### Publish and test

1. Click **Finish Up**, then **Publish**. React with the emoji on a message in that channel.
2. Open your direct messages with **ChatKeeper** and click **Confirm**. The step waits for this click; nothing is shared or deleted before it. The first step asks once, and the search step asks once more.
3. Open the workflow > **Activity** to see each step. A ChatKeeper error message says what to fix.

![Illustration: the workflow's Publish button (1) and its Activity list with a completed Export thread step (2). (illustration)](../internal/plugins/slack/help/workflow_publish.png)

Help keys: `app_token`, `bot_scopes`, `copy_bot_token`, `copy_user_token`, `create_app`, `find_admin`, `install_app`, `invite_bot`, `socket_mode`, `token.app_token`, `token.bot_token`, `token.cleanup_token`, `user_scopes`, `workflow.add_step`, `workflow.confirm`, `workflow.enable_steps`, `workflow.new_workflow`, `workflow.publish`, `workflow.use_outputs`. See [internal/plugins/slack/help/README.md](../internal/plugins/slack/help/README.md) to add one.
