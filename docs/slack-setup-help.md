# Slack setup: permissions and step-by-step help

<!-- Generated from internal/plugins/slack/guide.go by TestSetupHelpDoc; do not edit. -->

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

### Delete other people's posts (Optional)

Optional cleanup. Needs a User OAuth Token (xoxp-) from a workspace admin or owner. Not in the manifest; add these by hand only if you want it.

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
2. If Slack shows **Create from a manifest** with ChatKeeper's manifest already in the editor, go to the next step. If it shows **Create new app** instead, click **Paste a manifest**, then **Continue**; click **YAML** above the editor, select everything in it and paste the manifest you copy from this page (**App manifest (YAML)**).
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
4. You are back on **Installed App Settings** and the tokens are shown under **OAuth Tokens**.

Common mistakes:

- **Request to Install** instead of Install: your workspace requires admin approval. Send the request and wait for an admin to approve it.
- After adding scopes you must reinstall; old tokens keep the old permissions until you do.

![Slack's Installed App Settings page with the green Reinstall to Your Workspace button highlighted.](../internal/plugins/slack/help/install_app.png)

### Copy the Bot User OAuth Token (xoxb-)

1. Open **Install App** (or **OAuth & Permissions**) in the left menu of your app's settings.
2. Find **OAuth Tokens** and the field labelled **Bot User OAuth Token**. If there are two tokens, it is the one starting with xoxb-.
3. Click **Copy** next to it. The token starts with **xoxb-**.
4. Come back here, paste it into **Bot User OAuth Token (xoxb-)** and click **Test connection**.

Common mistakes:

- Do not copy the **User OAuth Token** (xoxp-), the **Client Secret** or the **Signing Secret**; only the token starting with xoxb- works here.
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

1. Do this signed in to Slack as a workspace **Admin** or **Owner**.
2. In your app's settings, click **OAuth & Permissions** in the left menu.
3. Scroll to **Scopes**, then **User Token Scopes** (below Bot Token Scopes).
4. Click **Add an OAuth Scope** and add each of: **chat:write**, **users:read**, **channels:history**, **groups:history**.
5. Scroll to the top and click **reinstall your app** (or **Install App** > **Reinstall to** &lt;your workspace>), then **Allow**.

Common mistakes:

- Adding them to **Bot Token Scopes**: a bot token can only delete ChatKeeper's own posts.
- Installing as a regular member: the token can then only delete your own messages.

![The User Token Scopes table on Slack's OAuth & Permissions page with the Add an OAuth Scope button highlighted.](../internal/plugins/slack/help/user_scopes.png)

### Copy the User OAuth Token (xoxp-), not the Bot token

1. After reinstalling with User Token Scopes, open **OAuth & Permissions** (or **Install App**).
2. Under **OAuth Tokens** there are now two tokens. Use the top one, labelled **User OAuth Token**.
3. Click **Copy** next to **User OAuth Token**. It starts with **xoxp-**.
4. Paste it into **Paste deletion token** here and click **Test**.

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
6. Paste it here into **App-Level Token (xapp-)** and click **Test connection**.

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

Help keys: `app_token`, `bot_scopes`, `copy_bot_token`, `copy_user_token`, `create_app`, `find_admin`, `install_app`, `invite_bot`, `socket_mode`, `user_scopes`. See [internal/plugins/slack/help/README.md](../internal/plugins/slack/help/README.md) to add one.
