//go:build darwin

package web

import (
	"context"
	"os/exec"
)

func init() {
	nativeFolderDialog = macFolderDialog
	nativeFolderOpen = func(ctx context.Context, path string) error { return exec.CommandContext(ctx, "open", path).Run() }
}
