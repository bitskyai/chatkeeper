package web

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
)

// Kept platform independent so command construction and output handling can be
// tested without a Mac. Only the darwin initializer installs this dialog.
func macFolderDialogCommand(ctx context.Context) *exec.Cmd {
	// activate brings the system dialog forward; no path is interpolated into code.
	script := `tell application "System Events"
activate
try
return POSIX path of (choose folder with prompt "Where should ChatKeeper keep saved threads?")
on error number -128
return ""
end try
end tell`
	return exec.CommandContext(ctx, "osascript", "-e", script)
}

func macFolderDialog(ctx context.Context) (string, error) {
	result, e := macFolderDialogCommand(ctx).Output()
	path := strings.TrimSuffix(string(result), "\n")
	if path != "" {
		path = filepath.Clean(path)
	}
	return path, e
}
