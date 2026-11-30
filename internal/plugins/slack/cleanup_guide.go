package slack

import (
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

const cleanupDetails = `A bot token (xoxb-) deletes only its own posts. For other people's posts, use an admin/owner User OAuth Token (xoxp-) and enable “Delete messages posted by others”. History scopes compare complete live threads; users:read verifies identity. Workspace permissions still apply. Credentials stay in the credential store and are never displayed.`

const cleanupOwnNote = "The bot token you already set up (xoxb-) deletes the bot's own posts, so no extra credential is needed. Paste a token below only to replace it. To delete other people's messages, turn on “Delete messages posted by others” for the User OAuth Token steps."

var cleanupSteps = []pluginapi.CleanupStep{
	{Text: "Open **OAuth & Permissions** in your Slack app settings.", Help: HelpUserScopes, Link: true},
	{Text: "The manifest includes these **User Token Scopes**. For an older app, add any missing ones under **User Token Scopes**:", Copy: cleanupUserScopes},
	{Text: "If you changed scopes, click **Reinstall to Workspace**, then **Allow**. A new app from the manifest needs just one install.", Help: HelpInstallApp},
	{Text: "Copy the **User OAuth Token**. It starts with xoxp-. Do not copy the **Bot User OAuth Token** (xoxb-) below it.", Help: HelpCopyUserToken},
	{Text: "Paste it below. It is checked as soon as you paste."},
}
