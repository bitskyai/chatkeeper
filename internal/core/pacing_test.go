package core

import (
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type pacedPlugin struct {
	pluginapi.Plugin
	every    time.Duration
	channels int
}

func (p *pacedPlugin) NextCapture(_ pluginapi.Workspace, channels int, _ time.Duration) (time.Duration, string) {
	p.channels = channels
	return p.every, "stretched"
}

type unpacedPlugin struct{ pluginapi.Plugin }

// Pacing contract: a plugin without a pacer, or one that answers nothing
// usable, leaves the configured interval alone.
func TestCaptureEveryKeepsTheConfiguredIntervalWithoutAPacer(t *testing.T) {
	base := 2 * time.Minute
	if got := (&Runtime{Plugin: unpacedPlugin{}}).captureEvery(base); got != base {
		t.Fatalf("no pacer: %v", got)
	}
	paced := &pacedPlugin{every: 5 * time.Minute}
	r := &Runtime{Plugin: paced}
	r.polled.Store(40)
	if got := r.captureEvery(base); got != 5*time.Minute || paced.channels != 40 {
		t.Fatalf("pacer: %v for %d channels", got, paced.channels)
	}
	paced.every = 0
	if got := r.captureEvery(base); got != base {
		t.Fatalf("a pacer answering zero: %v", got)
	}
}
