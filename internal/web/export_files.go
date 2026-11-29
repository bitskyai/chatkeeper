package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Thread files in the export folder share it with the user's own files, and
// a file name says nothing about who wrote it. ChatKeeper therefore records
// every thread file it writes (workspace, folder, relative path, thread and
// the SHA-256 of the bytes written) and treats a file as its own only while
// that record exists and the file on disk still has the recorded hash. Only
// such a file is ever replaced or removed; anything else at a name ChatKeeper
// wants (another thread's file, a user's notes, an export the user edited) is
// left alone and the new file gets a free name.

// exportRecord is one thread file ChatKeeper wrote.
type exportRecord struct{ rel, sha string }

// exportKey normalises the folder so a record matches however the export
// folder was spelled.
func exportKey(dir string) string {
	if abs, e := filepath.Abs(dir); e == nil {
		return abs
	}
	return filepath.Clean(dir)
}

func (a *App) exportRecords(workspace, dir string, k pluginapi.Key) []exportRecord {
	if a.db == nil {
		return nil
	}
	rows, e := a.db.Query("SELECT rel, sha256 FROM export_files WHERE workspace=? AND dir=? AND channel=? AND root=? ORDER BY rel", workspace, exportKey(dir), k.Channel, k.RootTS)
	if e != nil {
		return nil
	}
	defer rows.Close()
	out := []exportRecord{}
	for rows.Next() {
		var r exportRecord
		if rows.Scan(&r.rel, &r.sha) == nil {
			out = append(out, r)
		}
	}
	return out
}

func (a *App) recordExport(workspace, dir, rel string, k pluginapi.Key, sha string) error {
	if a.db == nil {
		return errors.New("no state database")
	}
	_, e := a.db.Exec("INSERT INTO export_files(workspace,dir,rel,channel,root,sha256,updated) VALUES(?,?,?,?,?,?,?) ON CONFLICT(workspace,dir,rel) DO UPDATE SET channel=excluded.channel,root=excluded.root,sha256=excluded.sha256,updated=excluded.updated", workspace, exportKey(dir), filepath.Clean(rel), k.Channel, k.RootTS, sha, time.Now().Unix())
	return e
}

func (a *App) forgetExport(workspace, dir, rel string) {
	if a.db != nil {
		_, _ = a.db.Exec("DELETE FROM export_files WHERE workspace=? AND dir=? AND rel=?", workspace, exportKey(dir), filepath.Clean(rel))
	}
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// regularHash hashes the regular file at rel inside root; a missing file, a
// symlink or anything else that is not a regular file reports false.
func regularHash(root *os.Root, rel string) (string, bool) {
	info, e := root.Lstat(rel)
	if e != nil || !info.Mode().IsRegular() {
		return "", false
	}
	f, e := root.OpenFile(rel, os.O_RDONLY|syscallNoFollow, 0)
	if e != nil {
		return "", false
	}
	defer f.Close()
	h := sha256.New()
	if _, e := io.Copy(h, f); e != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// ownExports lists, sorted, the files in folder sub with extension ext that
// ChatKeeper recorded as k's export and that are unchanged on disk. Records
// whose file is gone, replaced or edited are dropped; an edited file is kept
// and logged, never touched again.
func (a *App) ownExports(root *os.Root, workspace, dir, sub, ext string, k pluginapi.Key) []string {
	folder := filepath.Clean(sub)
	out := []string{}
	for _, r := range a.exportRecords(workspace, dir, k) {
		if filepath.Dir(r.rel) != folder || filepath.Ext(r.rel) != ext {
			continue
		}
		h, ok := regularHash(root, r.rel)
		switch {
		case !ok:
			a.forgetExport(workspace, dir, r.rel)
		case h != r.sha:
			slog.Warn("thread file changed since ChatKeeper saved it; keeping it and writing a new file", "workspace", workspace, "channel", k.Channel, "root", k.RootTS)
			a.forgetExport(workspace, dir, r.rel)
		default:
			out = append(out, r.rel)
		}
	}
	slices.Sort(out)
	return out
}

// freeName returns sub/base+suffix, or with " (n)" inserted before suffix,
// for the first n at which nothing exists yet.
func freeName(root *os.Root, sub, base, suffix string) (string, error) {
	for n := 1; n <= 1000; n++ {
		name := base + suffix
		if n > 1 {
			name = base + " (" + strconv.Itoa(n) + ")" + suffix
		}
		rel := filepath.Join(sub, name)
		if _, e := root.Lstat(rel); errors.Is(e, fs.ErrNotExist) {
			return rel, nil
		} else if e != nil {
			return "", e
		}
	}
	return "", errors.New("no free file name")
}
