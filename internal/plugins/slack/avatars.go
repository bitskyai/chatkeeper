package slack

import (
	"context"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// saveAvatars adds the authors' pictures to a thread being saved. Until
// avatars exist it adds nothing.
func saveAvatars(context.Context, *Session, *pluginapi.Snapshot) {}
