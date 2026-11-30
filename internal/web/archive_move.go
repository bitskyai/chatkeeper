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
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// moveArchive moves a workspace's archive folder to dest safely: no cleanup
// and no workflow step runs meanwhile, capture is suspended, the copy is
// verified thread by thread before the configuration switches to it, and the
// old folder is kept. It returns the number of threads moved.
func (a *App) moveArchive(ctx context.Context, id, dest string) (int, error) {
	if _, err := a.checkArchiveFolder(id, dest); err != nil {
		return 0, err
	}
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
	if !filepath.IsAbs(dest) || strings.ContainsRune(dest, 0) {
		return 0, errors.New("the new archive folder must be an absolute path")
	}
	dest = filepath.Clean(dest)
	// Compare real paths: a symlink anywhere above dest, even when the
	// folders below it do not exist yet, must not hide an overlap.
	resolved, e := resolveExisting(dest)
	if e != nil {
		return 0, errors.New("cannot check the new archive folder")
	}
	dest = resolved
	if a.opts.Mode == "server" && !confined(StorageRoot(a.opts.Home, a.opts.Mode), dest) {
		if root, e := resolveExisting(StorageRoot(a.opts.Home, a.opts.Mode)); e != nil || !confined(root, dest) {
			return 0, errors.New("choose a folder inside the server data root")
		}
	}
	if overlapReal(current, dest) {
		return 0, errors.New("the new folder must be outside the current archive folder (and not contain it)")
	}
	for _, o := range others {
		if overlapReal(o, dest) {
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

	// Folders MkdirAll creates are synced too, up to the first that existed.
	existing := filepath.Dir(dest)
	for {
		if _, e := os.Lstat(existing); e == nil || filepath.Dir(existing) == existing {
			break
		}
		existing = filepath.Dir(existing)
	}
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
	// The copy must survive a power loss before the configuration points at
	// it: every copied folder is synced (files were synced as written).
	if e := syncTree(staging); e != nil {
		return 0, errors.New("cannot flush the copy to disk; nothing changed")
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
	// Make the rename durable before switching the configuration.
	flushed := error(nil)
	for d := filepath.Dir(dest); flushed == nil; d = filepath.Dir(d) {
		flushed = syncDir(d)
		if d == existing || filepath.Dir(d) == d {
			break
		}
	}
	if flushed != nil {
		_ = os.RemoveAll(dest)
		return 0, errors.New("cannot flush the new archive folder to disk; nothing changed")
	}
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

// resolveExisting resolves symlinks in the longest existing prefix of p and
// appends the rest, so a path whose last folders do not exist yet still
// resolves through a symlinked ancestor.
func resolveExisting(p string) (string, error) {
	p = filepath.Clean(p)
	rest := []string{}
	for {
		if _, e := os.Lstat(p); e == nil {
			real, e := filepath.EvalSymlinks(p)
			if e != nil {
				return "", e
			}
			return filepath.Join(append([]string{real}, rest...)...), nil
		} else if !os.IsNotExist(e) {
			return "", e
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(append([]string{p}, rest...)...), nil
		}
		rest = append([]string{filepath.Base(p)}, rest...)
		p = parent
	}
}

// overlapReal compares an existing archive folder with an already resolved
// path, both by their given and their real path.
func overlapReal(archive, resolved string) bool {
	if overlapPath(archive, resolved) {
		return true
	}
	real, e := resolveExisting(archive)
	return e != nil || overlapPath(real, resolved)
}

// syncDir flushes a folder's entries to disk. Replaceable in tests.
var syncDir = func(path string) error {
	d, e := os.Open(path)
	if e != nil {
		return e
	}
	e = d.Sync()
	if c := d.Close(); e == nil {
		e = c
	}
	return e
}

// syncTree syncs every folder under root, deepest first, then root.
func syncTree(root string) error {
	dirs := []string{}
	if e := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	}); e != nil {
		return e
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if e := syncDir(dirs[i]); e != nil {
			return e
		}
	}
	return nil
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

// checkArchiveFolder checks a choice before asking the user to confirm a move.
func (a *App) checkArchiveFolder(id, dest string) (string, error) {
	if !filepath.IsAbs(dest) || strings.ContainsRune(dest, 0) {
		return "", errors.New("choose a folder using its full path")
	}
	dest, e := resolveExisting(dest)
	if e != nil {
		return "", errors.New("that folder cannot be opened")
	}
	if a.opts.Mode == "server" {
		root, e := resolveExisting(StorageRoot(a.opts.Home, a.opts.Mode))
		if e != nil || !confined(root, dest) {
			return "", errors.New("choose a folder inside the server data folder")
		}
	}
	cfg, e := config.Load(a.opts.Config, false)
	if e != nil {
		return "", errors.New("settings cannot be opened")
	}
	var current string
	for _, entry := range cfg.Workspaces {
		if entry.Workspace.ID == id {
			current = entry.Workspace.Storage
		}
		if overlapReal(entry.Workspace.Storage, dest) {
			return "", errors.New("choose a folder outside the current archive folder and other saved-thread folders, without containing them")
		}
	}
	if current == "" {
		return "", errors.New("workspace not found")
	}
	var needed int64
	if e = filepath.WalkDir(current, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err == nil && info.Mode().IsRegular() {
			needed += info.Size()
		}
		return err
	}); e != nil {
		return "", errors.New("the current folder cannot be read. Nothing changed")
	}
	if entries, e := os.ReadDir(dest); e == nil {
		if len(entries) > 0 {
			return "", errors.New("choose an empty folder so existing files stay safe")
		}
	} else if !os.IsNotExist(e) {
		return "", errors.New("that folder cannot be opened. Choose an empty folder")
	}
	parent := dest
	for {
		if info, e := os.Stat(parent); e == nil {
			if !info.IsDir() {
				return "", errors.New("choose a folder, not a file")
			}
			break
		} else if !os.IsNotExist(e) {
			return "", errors.New("the folder cannot be created")
		}
		next := filepath.Dir(parent)
		if next == parent {
			return "", errors.New("the folder cannot be created")
		}
		parent = next
	}
	probe, e := os.CreateTemp(parent, ".chatkeeper-write-check-")
	if e != nil {
		return "", errors.New("cannot write to that folder. Choose another folder")
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	// The copy stages beside dest, so an existing writable destination is
	// insufficient when its parent cannot create or replace entries.
	stagingParent := filepath.Dir(dest)
	for {
		if _, err := os.Stat(stagingParent); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return "", errors.New("cannot open the parent folder. Choose another folder")
		}
		stagingParent = filepath.Dir(stagingParent)
	}
	stagingProbe, err := os.CreateTemp(stagingParent, ".chatkeeper-write-check-")
	if err != nil {
		return "", errors.New("cannot write to the parent folder to prepare the move. Choose another folder")
	}
	_ = stagingProbe.Close()
	_ = os.Remove(stagingProbe.Name())
	available, e := folderFreeBytes(parent)
	if e != nil {
		return "", errors.New("could not check the free space in that folder. Choose another folder")
	}
	if available < uint64(needed) {
		return "", errors.New("there is not enough free space in that folder. Choose another folder")
	}
	return fmt.Sprintf("✓ %s free, %s needed", humanBytes(available), humanBytes(uint64(needed))), nil
}

func humanBytes(n uint64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	if n >= 1<<20 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", (n+1023)/1024)
}

// df reports the space available to this user. The path is an argument, never
// shell code; LC_ALL keeps the numeric output stable on macOS and Linux.
func folderFreeBytes(path string) (uint64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if runtime.GOOS == "windows" {
		cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `([System.IO.DriveInfo]::new([System.IO.Path]::GetPathRoot($env:CK_FOLDER_SPACE_PATH))).AvailableFreeSpace`)
		cmd.Env = append(os.Environ(), "CK_FOLDER_SPACE_PATH="+path)
		output, e := cmd.Output()
		if e != nil {
			return 0, e
		}
		return strconv.ParseUint(strings.TrimSpace(string(output)), 10, 64)
	}
	cmd := exec.CommandContext(ctx, "df", "-Pk", path)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	output, e := cmd.Output()
	if e != nil {
		return 0, e
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) < 2 {
		return 0, errors.New("no disk space result")
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return 0, errors.New("invalid disk space result")
	}
	blocks, e := strconv.ParseUint(fields[3], 10, 64)
	return blocks * 1024, e
}
