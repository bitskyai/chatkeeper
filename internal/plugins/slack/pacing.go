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
