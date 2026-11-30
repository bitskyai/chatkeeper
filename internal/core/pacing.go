package core

import (
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// captureEvery is the polling interval for the next round: the configured
// one (base), unless the plugin paces capture (pluginapi.CapturePacer) and
// asks for another.
func (r *Runtime) captureEvery(base time.Duration) time.Duration {
	pacer, ok := r.Plugin.(pluginapi.CapturePacer)
	if !ok {
		return base
	}
	next, _ := pacer.NextCapture(r.Workspace, int(r.polled.Load()), base)
	if next <= 0 {
		return base
	}
	return next
}
