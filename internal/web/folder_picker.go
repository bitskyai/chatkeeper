package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var nativeFolderDialog func(context.Context) (string, error)
var nativeFolderOpen func(context.Context, string) error

type folderChoice struct{ Name, URL string }
type folderBrowser struct {
	Path, Parent, Workspace, CSRF, Error string
	Children                             []folderChoice
}

func folderURL(workspace, path string) string {
	return "/settings/?" + url.Values{"workspace": {workspace}, "folder": {"1"}, "path": {path}}.Encode()
}
func (a *App) checkedFolder(path string) (string, error) {
	if path == "" {
		path = StorageRoot(a.opts.Home, a.opts.Mode)
	}
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", errors.New("choose a folder using its full path")
	}
	real, e := filepath.EvalSymlinks(filepath.Clean(path))
	if e != nil {
		return "", errors.New("that folder cannot be opened. Choose another folder")
	}
	if a.opts.Mode == "server" {
		root, e := filepath.EvalSymlinks(StorageRoot(a.opts.Home, a.opts.Mode))
		if e != nil || !confined(root, real) {
			return "", errors.New("choose a folder inside the server data folder")
		}
	}
	return real, nil
}
func (a *App) folderBrowser(r *http.Request) *folderBrowser {
	b := &folderBrowser{Workspace: r.FormValue("workspace"), Children: []folderChoice{}}
	_, b.CSRF = a.session(r)
	path, e := a.checkedFolder(r.FormValue("path"))
	if e != nil {
		b.Error = e.Error()
		return b
	}
	b.Path = path
	entries, e := os.ReadDir(path)
	if e != nil {
		b.Error = "That folder cannot be opened. Choose another folder."
		return b
	}
	parent := filepath.Dir(path)
	if checked, e := a.checkedFolder(parent); e == nil && checked != path {
		b.Parent = folderURL(b.Workspace, checked)
	}
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			b.Children = append(b.Children, folderChoice{Name: entry.Name(), URL: folderURL(b.Workspace, filepath.Join(path, entry.Name()))})
		}
	}
	return b
}
func (a *App) foldersAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b := a.folderBrowser(r)
	status := 200
	if b.Error != "" {
		status = 400
	}
	jsonReply(w, status, b)
}
func (a *App) createFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path, e := a.checkedFolder(r.FormValue("path"))
	name := strings.TrimSpace(r.FormValue("name"))
	if e != nil || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		http.Error(w, "Choose a folder and give the new folder a name without slashes.", 400)
		return
	}
	dest := filepath.Join(path, name)
	// OpenRoot keeps creation within the checked parent even if a link changes.
	root, e := os.OpenRoot(path)
	if e != nil {
		http.Error(w, "This folder cannot be opened.", 400)
		return
	}
	defer root.Close()
	if e = root.Mkdir(name, 0700); e != nil {
		http.Error(w, "The folder could not be created. It may already exist, or ChatKeeper cannot write here.", 400)
		return
	}
	http.Redirect(w, r, folderURL(r.FormValue("workspace"), dest), http.StatusSeeOther)
}
func (a *App) pickFolder(w http.ResponseWriter, r *http.Request) {
	if a.opts.Mode != "desktop" {
		jsonReply(w, 404, map[string]string{"error": "not found"})
		return
	}
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		jsonReply(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	if nativeFolderDialog == nil {
		if r.FormValue("return") == "settings" {
			http.Redirect(w, r, folderURL(r.FormValue("workspace"), ""), http.StatusSeeOther)
			return
		}
		jsonReply(w, 501, map[string]string{"error": "The system folder dialog is not available yet on this device. Use Change folder in Settings."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	path, e := nativeFolderDialog(ctx)
	if e != nil {
		jsonReply(w, 400, map[string]string{"error": "The folder dialog could not open. Choose a folder in Settings instead."})
		return
	}
	if r.FormValue("return") == "settings" {
		target := "/settings/"
		if path != "" {
			target = "/settings/advanced?" + url.Values{"workspace": {r.FormValue("workspace")}, "selected": {path}}.Encode()
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	jsonReply(w, 200, map[string]any{"path": path, "cancelled": path == ""})
}
