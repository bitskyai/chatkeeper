package slack

import (
	"context"
	"errors"
	"net/url"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// rejectedCodes are the Web API errors that mean Slack no longer accepts the
// token itself (as opposed to a network or rate-limit problem).
var rejectedCodes = map[string]bool{"invalid_auth": true, "not_authed": true, "token_revoked": true, "token_expired": true, "account_inactive": true, "team_disabled": true}

// probeChannelLimit bounds the per-channel checks of one probe.
const probeChannelLimit = 20

// ProbeHealth checks the bot token with auth.test and the chosen channels'
// membership with conversations.info (users.conversations when channels are
// automatic). Anything that cannot be checked is left unreported.
func (Plugin) ProbeHealth(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env) pluginapi.Health {
	out := pluginapi.Health{}
	token := env.Credentials["bot_token"]
	if token == "" {
		return out
	}
	c := NewClient(token, env.HTTP)
	if _, e := c.Call(ctx, "auth.test", nil); e != nil {
		var api apiError
		out.Rejected = errors.As(e, &api) && rejectedCodes[api.code]
		return out
	}
	if w.AutoChannels {
		doc, e := c.Call(ctx, "users.conversations", url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"1"}})
		if e == nil {
			if chs, ok := doc["channels"].([]any); ok && len(chs) == 0 {
				out.NoChannels = true
			}
		}
		return out
	}
	for i, cid := range w.Channels {
		if i >= probeChannelLimit {
			break
		}
		if !id(cid, "channel") {
			continue
		}
		doc, e := c.Call(ctx, "conversations.info", url.Values{"channel": {cid}})
		var api apiError
		switch {
		case errors.As(e, &api) && api.code == "not_in_channel":
			out.Missing = append(out.Missing, pluginapi.ChannelStatus{ID: cid})
		case errors.As(e, &api) && api.code == "channel_not_found":
			// A private channel the bot was removed from is invisible to it.
			out.Missing = append(out.Missing, pluginapi.ChannelStatus{ID: cid, Private: true})
		case e != nil:
		default:
			ch, _ := doc["channel"].(map[string]any)
			if ch["is_member"] != true && ch["is_archived"] != true {
				out.Missing = append(out.Missing, pluginapi.ChannelStatus{ID: cid, Name: str(ch["name"]), Private: ch["is_private"] == true})
			}
		}
	}
	return out
}
