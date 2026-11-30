package slack

import (
	"net/url"
)

// AppManifest is the single source for the browser link and example manifest.
const AppManifest = `display_information:
  name: ChatKeeper
  description: Archive threads you mark with a reaction
features:
  bot_user:
    display_name: ChatKeeper
    always_online: false
oauth_config:
  scopes:
    user:
      - chat:write
      - users:read
      - channels:history
      - groups:history
    bot:
      - channels:join
      - channels:history
      - channels:read
      - groups:history
      - groups:read
      - reactions:read
      - files:read
      - users:read
      - emoji:read
      - chat:write
      - reactions:write
settings:
  event_subscriptions:
    bot_events:
      - reaction_added
      - reaction_removed
      - message.channels
      - message.groups
      - channel_rename
      - group_rename
  socket_mode_enabled: true
  org_deploy_enabled: false
  token_rotation_enabled: false
`

var requiredScopes = []string{"channels:history", "channels:read", "groups:history", "groups:read", "reactions:read", "files:read", "users:read"}

// optionalScopes unlock extras; setup continues without them.
var optionalScopes = map[string]string{"emoji:read": "custom workspace emoji in the reaction picker", "chat:write": "optional cleanup of the bot’s own posts and built-in workflow replies", "reactions:write": "optional built-in workflow notify reaction"}

// AppTokenScope is the only scope an app-level token needs for Socket Mode.
const AppTokenScope = "connections:write"

// AppTokenName is the suggested name for the app-level token.
const AppTokenName = "chatkeeper"

// CreateAppURL opens Slack's create-from-manifest dialog prefilled with AppManifest.
func CreateAppURL() string {
	return "https://api.slack.com/apps?new_app=1&manifest_yaml=" + url.QueryEscape(AppManifest)
}
