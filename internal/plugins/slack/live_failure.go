package slack

import (
	"strings"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// LiveFailure turns an apps.connections.open error code into one plain
// sentence with the settings page that fixes it. Paste is set only when a
// new app token fixes it; an unknown code is shown in small print.
func LiveFailure(code, teamID, appID string) pluginapi.LiveFailure {
	page := func(label, slug, help string) pluginapi.Link {
		u := AppSettingsURL(teamID, appID, slug)
		if u == AppsURL {
			label = "Open your Slack apps"
		}
		return pluginapi.Link{Label: label, URL: u, Help: help}
	}
	basic := page("Open Basic Information", "general", HelpAppToken)
	socket := page("Open Socket Mode", "socket-mode", HelpSocketMode)
	switch {
	case code == "not_allowed_token_type":
		return pluginapi.LiveFailure{Text: "That is not an app token. Copy the App-Level Token (starts with xapp-) from Basic Information.", Links: []pluginapi.Link{basic}, Paste: true}
	case code == "missing_scope":
		return pluginapi.LiveFailure{Text: "The app token needs the " + AppTokenScope + " permission. Create a new app-level token with " + AppTokenScope + " in Basic Information.", Links: []pluginapi.Link{basic}, Paste: true}
	case code == "invalid_auth" || code == "not_authed" || code == "token_revoked" || code == "token_expired" || code == "account_inactive":
		return pluginapi.LiveFailure{Text: "This app token no longer works. Create a new one in Basic Information.", Links: []pluginapi.Link{basic}, Paste: true}
	case strings.Contains(code, "socket_mode"):
		return pluginapi.LiveFailure{Text: "Turn on Socket Mode in your Slack app settings.", Links: []pluginapi.Link{socket}}
	case code == "ratelimited":
		return pluginapi.LiveFailure{Text: "Slack is busy right now. ChatKeeper tries the live connection again in a minute."}
	}
	links := []pluginapi.Link{socket, basic}
	if socket.URL == basic.URL {
		links = links[:1]
	}
	return pluginapi.LiveFailure{Text: "Slack would not open the live connection. Check that Socket Mode is on and the app token is current.", Code: code, Links: links}
}
