//go:build !windows

package web

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func TestWriteFileStaysInsideExportDir(t *testing.T) {
	base := t.TempDir()
	dir, outside := filepath.Join(base, "exports"), filepath.Join(base, "outside")
	for _, d := range []string{dir, outside} {
		if e := os.MkdirAll(d, 0o700); e != nil {
			t.Fatal(e)
		}
	}
	victim := filepath.Join(outside, "victim.md")
	if e := os.WriteFile(victim, []byte("keep"), 0o600); e != nil {
		t.Fatal(e)
	}
	// A parent folder that is a symlink out of the export folder.
	if e := os.Symlink(outside, filepath.Join(dir, "sub")); e != nil {
		t.Fatal(e)
	}
	if _, e := writeFile(dir, filepath.Join("sub", "victim.md"), []byte("pwned")); e == nil {
		t.Fatal("wrote through a parent symlink")
	}
	// A nested parent symlink created under a real folder.
	if e := os.MkdirAll(filepath.Join(dir, "real"), 0o700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, filepath.Join(dir, "real", "deeper")); e != nil {
		t.Fatal(e)
	}
	if _, e := writeFile(dir, filepath.Join("real", "deeper", "x", "victim.md"), []byte("pwned")); e == nil {
		t.Fatal("wrote through a nested parent symlink")
	}
	if _, e := os.Stat(filepath.Join(outside, "x")); e == nil {
		t.Fatal("created a folder outside the export folder")
	}
	// Planted symlinks at the old fixed temporary name and at the target.
	if e := os.Symlink(victim, filepath.Join(dir, "thread.md.tmp")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(victim, filepath.Join(dir, "target.md")); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"thread.md", "target.md"} {
		path, e := writeFile(dir, name, []byte("thread"))
		if e != nil {
			t.Fatal(name, e)
		}
		st, e := os.Lstat(path)
		if e != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
			t.Fatal(name, "not a private regular file", e)
		}
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("file outside the export folder was changed:", string(b))
	}
	for _, rel := range []string{"../x.md", "/etc/x.md", ""} {
		if _, e := writeFile(dir, rel, []byte("x")); e == nil {
			t.Fatal("accepted", rel)
		}
	}
	// No temporary files are left behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") && e.Name() != "thread.md.tmp" {
			t.Fatal("temporary file left", e.Name())
		}
	}
}

func TestDispatchRejectsWhenBusy(t *testing.T) {
	a := &App{actionSlots: make(chan struct{}, 1), ctx: context.Background()}
	a.actionSlots <- struct{}{}
	var got error
	calls := 0
	actionHost{a: a, id: "fixture"}.Dispatch(pluginapi.ActionRequest{Action: pluginapi.ActionSearchArchive}, func(_ context.Context, _ pluginapi.ActionResult, e error) { calls++; got = e })
	if calls != 1 || got != errBusy || !strings.Contains(got.Error(), "busy") {
		t.Fatal("busy dispatch", calls, got)
	}
	if len(a.actionSlots) != 1 {
		t.Fatal("rejected step took a slot")
	}
}
