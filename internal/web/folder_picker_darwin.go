//go:build darwin

package web

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
)

func init() {
	nativeFolderDialog = macFolderDialog
	nativeFolderOpen = func(ctx context.Context, path string) error { return exec.CommandContext(ctx, "open", path).Run() }
}
func macFolderDialog(ctx context.Context) (string, error) {
	// activate brings the system dialog forward; no path is interpolated into code.
	script := `tell application "System Events"
activate
try
return POSIX path of (choose folder with prompt "Where should ChatKeeper keep saved threads?")
on error number -128
return ""
end try
end tell`
	result, e := exec.CommandContext(ctx, "osascript", "-e", script).Output()
	path := strings.TrimSuffix(string(result), "\n")
	if path != "" {
		path = filepath.Clean(path)
	}
	return path, e
}
