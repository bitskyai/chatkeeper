package slack

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// noLatest is past every message id. Slack's default upper bound is the
// time on the server that answers, which may be behind the one that dated
// the newest message.
const noLatest = "9999999999.999999"

// Newest implements pluginapi.ChannelOrder: one conversations.history call
// for the last message of channel. A message's ts is its id and its place
// in the channel, so every first message that existed when Slack answered
// has a ts no later than the one returned.
//
// The call gives up at once while Slack asks for a pause instead of waiting
// it out; the host asks again later.
func (Plugin) Newest(ctx context.Context, _ pluginapi.Workspace, env pluginapi.Env, channel string) (time.Time, error) {
	token := env.Credentials["bot_token"]
	if !validToken(token, "xoxb-") || !id(channel, "channel") {
		return time.Time{}, pluginapi.ErrInvalid
	}
	c, cancel := context.WithTimeout(withoutWaiting(ctx), 10*time.Second)
	defer cancel()
	doc, e := NewClient(token, env.HTTP).Call(c, "conversations.history", url.Values{"channel": {channel}, "limit": {"1"}, "latest": {noLatest}, "inclusive": {"true"}})
	if e != nil {
		return time.Time{}, e
	}
	list, ok := doc["messages"].([]any)
	if !ok {
		return time.Time{}, pluginapi.ErrInvalid
	}
	var newest time.Time
	for _, v := range list {
		m, _ := v.(map[string]any)
		at, ok := posted(str(m["ts"]))
		if !ok {
			// An answer that cannot be read proves nothing.
			return time.Time{}, pluginapi.ErrInvalid
		}
		if at.After(newest) {
			newest = at
		}
	}
	return newest, nil
}

// Posted implements pluginapi.ChannelOrder: a thread's key is the ts of its
// first message.
func (Plugin) Posted(k pluginapi.Key) (time.Time, bool) { return posted(k.RootTS) }

// posted reads a message ts, seconds and microseconds, exactly.
func posted(ts string) (time.Time, bool) {
	if !id(ts, "ts") {
		return time.Time{}, false
	}
	whole, frac, _ := strings.Cut(ts, ".")
	sec, e := strconv.ParseInt(whole, 10, 64)
	if e != nil || sec <= 0 {
		return time.Time{}, false
	}
	micro, e := strconv.ParseInt((frac + "000000")[:6], 10, 64)
	if e != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, micro*1000), true
}
