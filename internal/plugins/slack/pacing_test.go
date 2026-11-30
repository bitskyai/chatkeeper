package slack

import (
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"testing"
	"time"
)

func TestCapturePacingLargeWorkspace(t *testing.T) {
	for _, tc := range []struct {
		channels   int
		base, want time.Duration
	}{{40, 30 * time.Second, 96 * time.Second}, {40, 2 * time.Minute, 2 * time.Minute}, {0, 2 * time.Minute, 2 * time.Minute}, {100, 2 * time.Minute, 4 * time.Minute}} {
		got, why := nextCapture(pluginapi.Workspace{}, tc.channels, tc.base)
		if got != tc.want || (got > tc.base && why == "") || (got == tc.base && why != "") {
			t.Fatalf("%+v: %v %q", tc, got, why)
		}
	}
}
