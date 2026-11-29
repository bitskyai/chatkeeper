package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/cleanup"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// moveArchive moves a workspace's archive folder to dest safely: no cleanup
// and no workflow step runs meanwhile, capture is suspended, the copy is
// verified thread by thread before the configuration switches to it, and the
// old folder is kept. It returns the number of threads moved.
func (a *App) moveArchive(ctx context.Context, id, dest string) (int, error) {
	cfg, e := config.Load(a.opts.Config, false)
	if e != nil {
		return 0, errors.New("cannot load workspace configuration")
	}
	var current string
	others := []string{}
	var raw map[string]any
	for _, w := range cfg.Workspaces {
		if w.Workspace.ID == id {
			current = w.Workspace.Storage
			_ = json.Unmarshal(w.Workspace.Settings, &raw)
		} else {
			others = append(others, w.Workspace.Storage)
		}
	}
	if current == "" || raw == nil {
		return 0, errors.New("workspace not found")
	}
	dest = strings.TrimSpace(dest)
	if !filepath.IsAbs(dest) || strings.ContainsRune(dest, 0) {
		return 0, errors.New("the new archive folder must be an absolute path")
	}
	dest = filepath.Clean(dest)
	if a.opts.Mode == "server" && !confined(StorageRoot(a.opts.Home, a.opts.Mode), dest) {
		return 0, errors.New("choose a folder inside the server data root")
	}
	if resolved, e := filepath.EvalSymlinks(filepath.Dir(dest)); e == nil {
		dest = filepath.Join(resolved, filepath.Base(dest))
	}
	if overlapPath(current, dest) {
		return 0, errors.New("the new folder must be outside the current archive folder (and not contain it)")
	}
	for _, o := range others {
		if overlapPath(o, dest) {
			return 0, errors.New("the new folder overlaps another workspace's archive")
		}
	}
	if info, e := os.Lstat(dest); e == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return 0, errors.New("the new archive folder already exists and is not an empty folder")
		}
		entries, e := os.ReadDir(dest)
		if e != nil || len(entries) > 0 {
			return 0, errors.New("the new archive folder must be empty")
		}
	} else if !os.IsNotExist(e) {
		return 0, errors.New("cannot check the new archive folder")
	}
	if !config.Writable(a.opts.Config) {
		return 0, errors.New("configuration is managed; change storage.path in your YAML")
	}

	runID, e := a.claimCleanupRun(id, "Archive move")
	if e != nil || runID == 0 {
		return 0, errors.New("a cleanup is running; move the archive when it finishes")
	}
	report := cleanup.Report{Workspace: id, Reason: "Archive move: failed"}
	defer func() {
		b, _ := json.Marshal(report)
		_, _ = a.db.Exec("UPDATE cleanup_runs SET report=?,status='complete' WHERE id=?", string(b), runID)
	}()
	a.builtin.mu.Lock()
	defer a.builtin.mu.Unlock()
	resume, e := a.Manager.SuspendCapture(id)
	if e != nil {
		return 0, errors.New("cannot pause capture for the move")
	}
	defer resume()

	if e := os.MkdirAll(filepath.Dir(dest), 0o700); e != nil {
		return 0, errors.New("cannot create the parent folder of the new archive")
	}
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	staging := filepath.Join(filepath.Dir(dest), "."+filepath.Base(dest)+".chatkeeper-move-"+hex.EncodeToString(suffix[:]))
	cleanupStaging := true
	defer func() {
		if cleanupStaging {
			_ = os.RemoveAll(staging)
		}
	}()
	if e := copyTree(current, staging); e != nil {
		return 0, fmt.Errorf("copy failed, nothing changed: %w", e)
	}
	n, e := verifyCopy(ctx, current, staging)
	if e != nil {
		return 0, fmt.Errorf("the copy did not verify, nothing changed: %w", e)
	}
	if _, e := os.Lstat(dest); e == nil {
		if e := os.Remove(dest); e != nil { // empty, checked above
			return 0, errors.New("cannot replace the empty destination folder")
		}
	}
	if e := os.Rename(staging, dest); e != nil {
		return 0, errors.New("cannot move the verified copy into place; nothing changed")
	}
	cleanupStaging = false
	store, _ := raw["storage"].(map[string]any)
	next := map[string]any{}
	for k, v := range store {
		next[k] = v
	}
	next["type"], next["path"] = "folder", dest
	raw["storage"] = next
	if e := config.UpdateValidated(a.opts.Config, id, raw, func(path string) error { _, err := config.Load(path, false); return err }); e != nil {
		_ = os.RemoveAll(dest)
		return 0, errors.New("cannot update the configuration; the archive stays where it was")
	}
	report.Reason = fmt.Sprintf("Archive move: %d threads verified; old folder kept", n)
	return n, nil
}

func overlapPath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	sep := string(filepath.Separator)
	return a == b || strings.HasPrefix(a, b+sep) || strings.HasPrefix(b, a+sep)
}

// copyTree copies regular files and folders from src into a new dst,
// keeping permissions and syncing every file. Symlinks and other special
// files are refused: an archive never contains them.
func copyTree(src, dst string) error {
	if e := os.Mkdir(dst, 0o700); e != nil {
		return e
	}
	root, e := os.OpenRoot(src)
	if e != nil {
		return e
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		info, e := d.Info()
		if e != nil {
			return e
		}
		switch {
		case d.IsDir():
			return os.Mkdir(target, info.Mode().Perm()|0o700)
		case info.Mode().IsRegular():
			in, e := root.Open(filepath.FromSlash(rel))
			if e != nil {
				return e
			}
			defer in.Close()
			out, e := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscallNoFollow, info.Mode().Perm())
			if e != nil {
				return e
			}
			_, e = io.Copy(out, in)
			if e == nil {
				e = out.Sync()
			}
			if c := out.Close(); e == nil {
				e = c
			}
			return e
		}
		return fmt.Errorf("unexpected special file %s in the archive", rel)
	})
}

// verifyCopy opens both archives and checks that every thread reads back
// (digest-verified) with an identical manifest.
func verifyCopy(ctx context.Context, src, dst string) (int, error) {
	from, e := storage.OpenReader(src)
	if e != nil {
		return 0, e
	}
	defer from.Close()
	to, e := storage.OpenReader(dst)
	if e != nil {
		return 0, e
	}
	defer to.Close()
	want, e := from.Keys(ctx)
	if e != nil {
		return 0, e
	}
	got, e := to.Keys(ctx)
	if e != nil {
		return 0, e
	}
	order := func(x, y pluginapi.Key) int { return strings.Compare(x.Channel+"/"+x.RootTS, y.Channel+"/"+y.RootTS) }
	slices.SortFunc(want, order)
	slices.SortFunc(got, order)
	if !slices.Equal(want, got) {
		return 0, errors.New("thread lists differ")
	}
	for _, k := range want {
		a, e := from.Read(ctx, k)
		if e != nil || a == nil {
			return 0, fmt.Errorf("thread %s/%s unreadable in the current archive", k.Channel, k.RootTS)
		}
		b, e := to.Read(ctx, k)
		if e != nil || b == nil || !bytes.Equal(a.Documents["manifest.json"], b.Documents["manifest.json"]) {
			return 0, fmt.Errorf("thread %s/%s differs in the copy", k.Channel, k.RootTS)
		}
	}
	return len(want), nil
}
