# Set up ChatKeeper with a coding agent

A coding agent (Claude Code, Codex or similar) can run the whole Slack setup
from a terminal. You do two things only Slack lets a person do: install the app
in your workspace and, for instant capture, create the app-level token. The
wizard shows the same instructions as a copyable prompt under **Set up with an
AI agent** on its first page; `chatkeeper setup slack --print-agent-prompt`
prints it.

Rules for the agent: never print, log, paste into chat or commit a token. Pass
tokens only through environment variables. `chatkeeper setup` reads them from
the variables you name, stores them in ChatKeeper's secret store (the OS
keychain on a desktop, `secrets.env` with mode 0600 on a server) and prints a
JSON result that never contains token values.

The browser uses three screens: **Connect**, **Your rule**, **Try it**. Workspace
name and archive folder come from the team and can be edited under **More
options**. Save thread file and notify (📥) start on. On **Try it**, post a test
thread or react to one; checks run every five seconds for up to five minutes
while the page is open. **Done** opens the dashboard. Instant mode can be added
later from **Make it instant**. Existing workspaces keep their settings.

## 1. Create the Slack app from the manifest

```sh
chatkeeper setup slack --print-manifest > chatkeeper-manifest.yaml
```

The manifest is the same one the wizard uses (single source in the Slack
plugin): bot and user scopes, the reaction and message events, and
`socket_mode_enabled: true`.

- **By hand (one click):** open <https://api.slack.com/apps?new_app=1>, choose
  **Paste a manifest** > **Continue**, switch the editor to YAML, paste the
  file, pick the workspace, then **Next** and **Create**.
- **By API (optional):** with a Slack app configuration token in
  `SLACK_CONFIG_TOKEN`, call
  [`apps.manifest.create`](https://docs.slack.dev/reference/methods/apps.manifest.create)
  with the manifest as JSON. It returns the app id and OAuth credentials; it
  does not install the app or return a bot token.

## 2. Human: install once and hand over both tokens

Ask the user to open the new app, click **Install App > Install to <workspace> >
Allow**, then open **OAuth & Permissions**. The single install gives both
**Bot User OAuth Token** (`xoxb-`) and **User OAuth Token** (`xoxp-`). Put them
in `SLACK_BOT_TOKEN` and `SLACK_USER_TOKEN` in the agent's shell. The user token
is stored automatically as the deletion credential. Admins/owners can delete
everyone's messages; regular members can delete only their own. Missing or
rejected user credentials leave deletion unavailable. Saving tokens does not
enable deletion; the browser asks once on **Your rule**, and the CLI requires
`--after-archive delete|keep`.
Installing requires a person to approve the OAuth screen.
Step-by-step instructions with screenshots for every Slack-side click are in
[slack-setup-help.md](slack-setup-help.md).

## 3. Human, optional: create the app-level token

Live events (Socket Mode) let ChatKeeper archive a thread the moment someone
reacts on any message. Without them ChatKeeper polls every two minutes and only
sees reactions on the first message of a thread.

Slack has no API that creates app-level tokens: `apps.manifest.create` returns
only the app id and OAuth credentials, and Slack's
[Socket Mode guide](https://docs.slack.dev/apis/events-api/using-socket-mode)
and [token reference](https://docs.slack.dev/authentication/tokens) generate
them in the app's settings. So this is one human click sequence:

1. Open the app's **Basic Information** page:
   `https://app.slack.com/app-settings/<TEAM_ID>/<APP_ID>/general` (the setup
   JSON prints this link once the bot token is known), scroll to
   **App-Level Tokens**, click **Generate Token and Scopes**.
2. Name it `chatkeeper`.
3. **Add Scope** `connections:write` (the only scope it needs).
4. **Generate**, copy the `xapp-` token into `SLACK_APP_TOKEN`.
5. On **Socket Mode** (`https://app.slack.com/app-settings/<TEAM_ID>/<APP_ID>/socket-mode`)
   make sure **Enable Socket Mode** is on. The manifest turns it on.

Slack moved app settings to `app.slack.com/app-settings/<team>/<app>/...`;
older `api.slack.com/apps/<app>/socket-mode` links return 404.

## 4. Validate without saving

```sh
chatkeeper setup slack --dry-run --channels auto --reactions file_cabinet
```

This runs exactly the wizard's checks: the bot token (`auth.test`, workspace,
bot user, every required scope), the app-level token (a real Socket Mode
handshake that must report the bot token's app), the channel list and the
reactions. `SLACK_BOT_TOKEN`, `SLACK_USER_TOKEN` and `SLACK_APP_TOKEN` are used
when set; name other variables with `--bot-token-env VAR`,
`--cleanup-token-env VAR` and `--app-token-env VAR`. A
failing check sets `"ok": false`, names `failed_step`, explains the fix in
`messages` or `field_errors` and lists the pages to open in `links`. The exit
code is non-zero on failure.

Ask the user which channels and reactions to watch. `--channels` takes channel
ids, names (`general` or `#general`) or `auto` (every channel the bot is
invited to); `--reactions` takes emoji names without colons, comma-separated.

## 5. Save

Ask the user what happens after a thread is archived, and pass their answer;
setup never chooses:

- `--after-archive delete`: a thread the user marks is saved, then deleted
  from Slack one minute later (an hourglass reaction shows during that
  minute; removing the reaction cancels). Needs `SLACK_USER_TOKEN`. Only the
  installer's reactions save and delete, and threads marked before setup are
  saved but never deleted.
- `--after-archive keep`: archive only.

```sh
chatkeeper setup slack --workspace-name team --after-archive delete \
  --channels auto --reactions file_cabinet
```

Optional flags: `--storage PATH` (archive folder), `--match all` (require all
reactions), `--skip app_token` (polling only even if `SLACK_APP_TOKEN` is set),
`--replace` (overwrite a workspace of the same name), `--config PATH`,
`--mode desktop|server`. `chatkeeper setup slack --help` lists every option.

The result looks like this (ids shortened):

```json
{
  "ok": true,
  "platform": "slack",
  "workspace": "team",
  "config": "/home/me/.config/chatkeeper/config.yaml",
  "storage": "/home/me/ChatKeeper/team",
  "credentials": {"app_token": "stored as CHATKEEPER_..._APP_TOKEN", "bot_token": "stored as CHATKEEPER_..._BOT_TOKEN"},
  "settings": {"team_id": "T...", "app_id": "A...", "channels": "auto", "trigger": {"reactions": ["file_cabinet"], "match": "any", "who": "any"}},
  "steps": [{"id": "connect", "ok": true, "checks": [...]}, {"id": "app_token", "ok": true}, {"id": "channels", "ok": true}, {"id": "trigger", "ok": true}]
}
```

## 6. Run

Start ChatKeeper with `chatkeeper` (a running instance reloads the new
workspace within seconds). Selecting a public channel joins it automatically.
For private channels, ask the user to invite the bot with `/invite @ChatKeeper`.

## MCP setup tools

The stdio MCP server (`chatkeeper mcp`) also offers two read-only tools:

- `setup_status`: platforms, configured workspaces and which credentials are
  present (`true`/`false`, never values), plus optional actions still
  available, such as enabling instant capture.
- `validate_setup` (`workspace`): re-runs the connection tests with the stored
  credentials and returns each check, redacted. It saves nothing.

Before any workspace is configured (no config file yet), `chatkeeper mcp`
starts in setup-only mode with just these two tools, so `setup_status` can say
what to run next.

Configuration itself is done with `chatkeeper setup`, not over MCP. HTTP MCP
(`/mcp`) does not offer these tools.

The browser setup is Connect Slack → Your rule → Try it. The pages are Home, Workflow, Saved threads, Activity and Settings. Workflow shows the sentence, then what starts it and the four steps (Save the thread, Make a thread file, Mark it, Delete it); every step has its own switch. New browser setup enables saving, thread files, 📥 notification and deletion after one minute, with consent. The folder is changed on Settings, under Folder. Workflow Builder steps are the Slack Workflow Builder card on Settings: it is Ready only after a step has run once, and it always says why it is not (see [docs/slack-workflow-steps.md](slack-workflow-steps.md)). Existing YAML schedules remain honoured; Workflow can stop a schedule. CLI agents must still ask the human to choose `--after-archive delete|keep`.
