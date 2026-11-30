package slack

import (
	"fmt"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"time"
)

// The gate spaces actual history sends (including pagination). This interval
// additionally prevents a polling round from continually outrunning its budget.
func nextCapture(_ pluginapi.Workspace, channels int, base time.Duration) (time.Duration, string) {
	if channels <= 0 {
		return base, ""
	}
	needed := time.Duration(channels) * (time.Minute / 25)
	if needed <= base {
		return base, ""
	}
	return needed, fmt.Sprintf("Checking %d channels takes longer than the usual interval. ChatKeeper spaces checks to avoid Slack's limits; add the App-Level Token to make it instant.", channels)
}

// capturePace derives Home's polling notice from locally stored channels only.
// Socket Mode does not use the periodic history sweep.
func capturePace(ws pluginapi.Workspace, env pluginapi.Env, facts pluginapi.WorkspaceFacts) pluginapi.WorkspaceFacts {
	if env.Credentials["app_token"] != "" {
		return facts
	}
	channels := len(ws.Channels)
	if ws.AutoChannels {
		channels = 0
		for _, ch := range facts.Channels {
			if ch.Group == "member" {
				channels++
			}
		}
	}
	base := ws.PollInterval
	if base <= 0 {
		base = 2 * time.Minute
	}
	every, why := nextCapture(ws, channels, base)
	if why != "" {
		facts.Rate.CaptureEvery, facts.Rate.CaptureWhy = every, why
	}
	return facts
}
