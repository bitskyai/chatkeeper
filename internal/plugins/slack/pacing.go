package slack

import (
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// nextCapture is the polling interval for a workspace reading this many
// channels. Until pacing exists it is the configured one.
func nextCapture(_ pluginapi.Workspace, _ int, base time.Duration) (time.Duration, string) {
	return base, ""
}
