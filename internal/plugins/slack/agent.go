package slack

// SetupManifest implements pluginapi.AgentSetup.
func (Plugin) SetupManifest() string { return AppManifest }

// AgentPrompt implements pluginapi.AgentSetup. It names environment variables,
// never token values, and leaves the two Slack-only clicks to the human.
func (Plugin) AgentPrompt() string { return agentPrompt }

// agentPrompt mirrors docs/agent-setup.md.
const agentPrompt = `Set up ChatKeeper for my Slack workspace. Follow docs/agent-setup.md in the ChatKeeper repository (https://github.com/bitskyai/chatkeeper/blob/main/docs/agent-setup.md). Never print, log or commit tokens.

1. Run "chatkeeper setup slack --print-manifest > chatkeeper-manifest.yaml". Create the app from it: open https://api.slack.com/apps?new_app=1, choose "Paste a manifest" > Continue, switch to YAML, paste it, pick my workspace, Next, Create. (With a Slack configuration token you may call apps.manifest.create instead.)
2. Ask me to click Install App > Install to <workspace> > Allow, then open OAuth & Permissions and put the Bot User OAuth Token (xoxb-) in SLACK_BOT_TOKEN and User OAuth Token (xoxp-) in SLACK_USER_TOKEN. One install gives both tokens. The user token is stored as the deletion credential; admin/owner accounts can delete everyone’s messages, members only their own. Saving it does not enable deletion.
3. Optional, for instant capture: Slack has no API for app-level tokens, so ask me to open Basic Information > App-Level Tokens > Generate Token and Scopes, name it chatkeeper, add the scope connections:write, Generate, and put the xapp- token in SLACK_APP_TOKEN. Socket Mode must be on (the manifest enables it).
4. Validate without saving: "chatkeeper setup slack --dry-run --channels auto --reactions file_cabinet". Fix whatever the JSON result reports (each failed check says how). Ask me which channels and reactions to use.
5. Ask me whether threads I mark should be deleted from Slack one minute after they are archived (delete) or only archived (keep); never choose for me. Save: "chatkeeper setup slack --workspace-name <name> --after-archive <delete or keep> --channels <ids or names, or auto> --reactions <names>". Delete needs SLACK_USER_TOKEN; only my reactions save and delete, and threads I marked before setup are kept. SLACK_BOT_TOKEN, SLACK_USER_TOKEN and SLACK_APP_TOKEN are read when set (or name others with --bot-token-env / --cleanup-token-env / --app-token-env); without an app-level token ChatKeeper polls every two minutes. The command prints JSON and never prints tokens.
6. Start ChatKeeper with "chatkeeper" (or reload the running app). Selected public channels are joined automatically; for private channels invite the bot with /invite @ChatKeeper. Save thread file and notify (📥) start on. The browser offers Connect → Your rule (consent and More options) → Try it (five-second checks for five minutes); Make it instant is available later on the dashboard.`
