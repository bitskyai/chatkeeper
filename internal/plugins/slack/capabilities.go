package slack

import (
	"context"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// capabilities reports what works in this workspace, from the stored facts
// only. Until the report exists it says nothing.
func capabilities(context.Context, pluginapi.Workspace, pluginapi.Env) []pluginapi.Capability {
	return nil
}
