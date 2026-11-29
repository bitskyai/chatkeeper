//go:build !noslack && !windows

package web

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/export"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func ownershipApp(t *testing.T) (*App, pluginapi.Workspace, export.Thread) {
	t.Helper()
	db, e := openState(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = db.Close() })
	ws := pluginapi.Workspace{ID: "fixture", ExportDir: t.TempDir()}
	th := export.Thread{Channel: "CFIXTURE", RootTS: builtinRoot, Title: "Release", Messages: []export.Message{{Time: "2001-09-09T00:00:00Z"}}}
	return &App{db: db}, ws, th
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}

// A file at the name ChatKeeper would choose that it did not record as this
// thread's export (another channel's thread with the same timestamp, user
// notes mentioning the channel) is never adopted, overwritten or removed,
// even when the caller passes it as the earlier path.
func TestSaveThreadFileKeepsUnrecordedFiles(t *testing.T) {
	for _, tc := range []struct {
		name, file, content string
		prev                bool
	}{
		{"other channel at the chosen name", "2001-09-09 Release " + builtinRoot + ".md", "# Other thread\nCOTHER " + builtinRoot, false},
		{"other channel passed as prev", "2001-09-09 Release " + builtinRoot + ".md", "# Other thread\nCOTHER " + builtinRoot, true},
		{"user notes naming the channel", "2001-09-09 My notes " + builtinRoot + ".md", "My notes about CFIXTURE " + builtinRoot, false},
		{"user notes passed as prev", "2001-09-09 My notes " + builtinRoot + ".md", "My notes about CFIXTURE " + builtinRoot, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, nodb := range []bool{false, true} {
				a, ws, th := ownershipApp(t)
				if nodb {
					a = &App{}
				}
				other := filepath.Join(ws.ExportDir, tc.file)
				if e := os.WriteFile(other, []byte(tc.content), 0600); e != nil {
					t.Fatal(e)
				}
				prev := ""
				if tc.prev {
					prev = other
				}
				f, e := a.saveThreadFile(ws, th, "markdown", "", prev)
				if e != nil {
					t.Fatal(e)
				}
				if got := mustRead(t, other); got != tc.content {
					t.Fatalf("nodb=%v: unrelated file overwritten: %q", nodb, got)
				}
				if f.Path == other || mustRead(t, f.Path) != th.Markdown() {
					t.Fatalf("nodb=%v: export written to %s", nodb, f.Path)
				}
				if tc.file == "2001-09-09 Release "+builtinRoot+".md" && f.Name != "2001-09-09 Release (2) "+builtinRoot+".md" {
					t.Fatalf("nodb=%v: taken name not avoided: %s", nodb, f.Name)
				}
				// Saving again (title changed) keeps the user's file too.
				th2 := th
				th2.Title = "Renamed"
				if _, e := a.saveThreadFile(ws, th2, "markdown", "", f.Path); e != nil {
					t.Fatal(e)
				}
				if got := mustRead(t, other); got != tc.content {
					t.Fatalf("nodb=%v: unrelated file changed on re-save: %q", nodb, got)
				}
			}
		})
	}
}

// ChatKeeper replaces its own recorded export in place and removes its own
// unchanged duplicates, but keeps an export the user edited and writes a new
// file instead.
func TestSaveThreadFileOwnExports(t *testing.T) {
	a, ws, th := ownershipApp(t)
	first, e := a.saveThreadFile(ws, th, "markdown", "", "")
	if e != nil {
		t.Fatal(e)
	}
	if first.Name != "2001-09-09 Release "+builtinRoot+".md" {
		t.Fatal("name", first.Name)
	}
	th.Title = "Renamed"
	again, e := a.saveThreadFile(ws, th, "markdown", "", "")
	if e != nil || again.Path != first.Path || mustRead(t, first.Path) != th.Markdown() {
		t.Fatal("own export not replaced in place", again.Path, e)
	}

	// An unchanged duplicate ChatKeeper wrote earlier is removed.
	dup := "2001-09-09 Older " + builtinRoot + ".md"
	if _, e := writeFile(ws.ExportDir, dup, []byte("old export")); e != nil {
		t.Fatal(e)
	}
	if e := a.recordExport(ws.ID, ws.ExportDir, dup, builtinKey, digest([]byte("old export"))); e != nil {
		t.Fatal(e)
	}
	if _, e := a.saveThreadFile(ws, th, "markdown", "", first.Path); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(ws.ExportDir, dup)); !os.IsNotExist(e) {
		t.Fatal("own unchanged duplicate kept", e)
	}

	// The user edits the export: it is kept and a new file is written.
	edited := "my edits\n" + th.Markdown()
	if e := os.WriteFile(first.Path, []byte(edited), 0600); e != nil {
		t.Fatal(e)
	}
	next, e := a.saveThreadFile(ws, th, "markdown", "", first.Path)
	if e != nil {
		t.Fatal(e)
	}
	if mustRead(t, first.Path) != edited {
		t.Fatal("edited export overwritten")
	}
	if next.Path == first.Path || next.Name != "2001-09-09 Renamed "+builtinRoot+".md" {
		t.Fatal("new file", next.Name)
	}
	// A later save replaces the new file and still never touches the edit.
	if again, e := a.saveThreadFile(ws, th, "markdown", "", ""); e != nil || again.Path != next.Path || mustRead(t, first.Path) != edited {
		t.Fatal("later save", again.Path, e)
	}
	// Another thread with the same timestamp in another channel never sees
	// this thread's files as its own.
	o := th
	o.Channel = "COTHER"
	of, e := a.saveThreadFile(ws, o, "markdown", "", next.Path)
	if e != nil || of.Path == next.Path || mustRead(t, next.Path) != th.Markdown() {
		t.Fatal("other channel adopted this thread's file", of.Path, e)
	}
}
