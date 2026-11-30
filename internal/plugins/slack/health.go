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

// ProbeHealth says whether Slack still accepts the bot token and whether
// the bot is still in the chosen channels. With a fact store (the dashboard)
// it answers from the snapshot and never calls Slack itself; the first
// answer waits for the first read. Without one it checks now.
func (Plugin) ProbeHealth(ctx context.Context, w pluginapi.Workspace, env pluginapi.Env) pluginapi.Health {
	token := env.Credentials["bot_token"]
	if token == "" {
		return pluginapi.Health{}
	}
	if env.Facts == nil || w.ID == "" {
		c := NewClient(token, env.HTTP)
		if _, e := c.Call(ctx, "auth.test", nil); e != nil {
			var api apiError
			return pluginapi.Health{Rejected: errors.As(e, &api) && rejectedCodes[api.code]}
		}
		out, _ := liveHealth(ctx, w, c)
		return out
	}
	s := snapshotOf(w, env)
	if !s.usable() {
		return pluginapi.Health{}
	}
	s.awaitFirst(ctx, pluginapi.FactIdentity, pluginapi.FactHealth)
	var who identityFact
	if s.load(pluginapi.FactIdentity, &who) && who.Rejected {
		return pluginapi.Health{Rejected: true}
	}
	var h healthFact
	s.load(pluginapi.FactHealth, &h)
	return pluginapi.Health{Missing: h.Missing, NoChannels: h.NoChannels}
}

// liveHealth checks the chosen channels' membership with conversations.info
// (users.conversations when channels are automatic). A channel that cannot
// be checked is left unreported; the error says nothing at all could be.
func liveHealth(ctx context.Context, w pluginapi.Workspace, c *Client) (pluginapi.Health, error) {
	out := pluginapi.Health{}
	if w.AutoChannels {
		doc, e := c.Call(ctx, "users.conversations", url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"1"}})
		if e != nil {
			return out, errors.New("could not reach Slack to check the channels")
		}
		if chs, ok := doc["channels"].([]any); ok && len(chs) == 0 {
			out.NoChannels = true
		}
		return out, nil
	}
	checked, failed := 0, 0
	for i, cid := range w.Channels {
		if i >= probeChannelLimit {
			break
		}
		if !id(cid, "channel") {
			continue
		}
		checked++
		doc, e := c.Call(ctx, "conversations.info", url.Values{"channel": {cid}})
		var api apiError
		switch {
		case errors.As(e, &api) && api.code == "not_in_channel":
			out.Missing = append(out.Missing, pluginapi.ChannelStatus{ID: cid})
		case errors.As(e, &api) && api.code == "channel_not_found":
			// A private channel the bot was removed from is invisible to it.
			out.Missing = append(out.Missing, pluginapi.ChannelStatus{ID: cid, Private: true})
		case e != nil:
			failed++
		default:
			ch, _ := doc["channel"].(map[string]any)
			if ch["is_member"] != true && ch["is_archived"] != true {
				out.Missing = append(out.Missing, pluginapi.ChannelStatus{ID: cid, Name: str(ch["name"]), Private: ch["is_private"] == true})
			}
		}
	}
	if checked > 0 && failed == checked {
		return out, errors.New("could not reach Slack to check the channels")
	}
	return out, nil
}
