//go:build !windows

package web

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacFolderDialogCommandAndResults(t *testing.T) {
	// Fake only the unavailable OS program; exercise the real command builder
	// and output parser, including literal quotes and backslashes in paths.
	dir := t.TempDir()
	program := `#!/bin/sh
[ "$#" = 2 ] && [ "$1" = '-e' ] || exit 2
case "$2" in
 *'on error number -128'*'return ""'*) ;;
 *) exit 3 ;;
esac
printf '%s\n' "$DIALOG_RESULT"
`
	if err := os.WriteFile(filepath.Join(dir, "osascript"), []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, want := range []string{"", "/Users/owner/My 日本語 backups", `/Users/owner/a "quote" and \ backslash`} {
		t.Run(want, func(t *testing.T) {
			t.Setenv("DIALOG_RESULT", want)
			cmd := macFolderDialogCommand(context.Background())
			if len(cmd.Args) != 3 || cmd.Args[1] != "-e" {
				t.Fatalf("unexpected command: %q", cmd.Args)
			}
			if want != "" && strings.Contains(cmd.Args[2], want) {
				t.Fatal("path interpolated into AppleScript")
			}
			got, err := macFolderDialog(context.Background())
			if err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		})
	}
}
