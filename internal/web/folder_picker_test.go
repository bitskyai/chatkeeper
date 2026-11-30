//go:build !noslack && !windows

package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFolderBrowserAndCreation(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	root := StorageRoot(f.a.opts.Home, "server")
	if e := os.MkdirAll(filepath.Join(root, "Backups"), 0700); e != nil {
		t.Fatal(e)
	}
	f.a.opts.Mode = "server"
	login := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "http://127.0.0.1/", nil)
	if e := f.a.newSession(login, req); e != nil {
		t.Fatal(e)
	}
	cookie := login.Result().Cookies()[0]
	send := func(method, path string, v url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, r)
		return w
	}
	if e := os.WriteFile(filepath.Join(root, "private.txt"), []byte("hidden"), 0600); e != nil {
		t.Fatal(e)
	}
	outside := t.TempDir()
	if e := os.Symlink(outside, filepath.Join(root, "escape")); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{outside, filepath.Join(root, "escape")} {
		w := send("GET", "/api/folders?path="+url.QueryEscape(path), nil)
		if w.Code != 400 {
			t.Fatalf("escape accepted %d %s", w.Code, w.Body)
		}
	}
	w := send("GET", "/api/folders", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var listing folderBrowser
	if e := json.Unmarshal(w.Body.Bytes(), &listing); e != nil {
		t.Fatal(e)
	}
	if len(listing.Children) != 1 || listing.Children[0].Name != "Backups" {
		t.Fatalf("listing %+v", listing)
	}
	csrf := csrfOf(t, send("GET", "/settings/", nil).Body.String())
	w = send("POST", "/settings/folder/create", url.Values{"csrf": {csrf}, "path": {root}, "name": {"My 日本語 backups"}, "workspace": {"fixture"}})
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, e := os.Stat(filepath.Join(root, "My 日本語 backups")); e != nil {
		t.Fatal(e)
	}
	w = send("POST", "/settings/folder/create", url.Values{"csrf": {csrf}, "path": {root}, "name": {"../escape"}})
	if w.Code != 400 {
		t.Fatal("invalid name accepted", w.Code)
	}
}
func TestFolderDialogCancelAndUnicode(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	csrf := csrfOf(t, send("GET", "/settings/", nil).Body.String())
	old := nativeFolderDialog
	defer func() { nativeFolderDialog = old }()
	before, _ := os.ReadFile(f.a.opts.Config)
	nativeFolderDialog = func(context.Context) (string, error) { return "", nil }
	w := send("POST", "/api/desktop/pick-folder", url.Values{"csrf": {csrf}})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"cancelled":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	dest := filepath.Join(t.TempDir(), "My 日本語 backups")
	if e := os.Mkdir(dest, 0700); e != nil {
		t.Fatal(e)
	}
	nativeFolderDialog = func(context.Context) (string, error) { return dest, nil }
	w = send("POST", "/api/desktop/pick-folder", url.Values{"csrf": {csrf}})
	var result map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	if result["path"] != dest {
		t.Fatal(w.Body.String())
	}
	after, _ := os.ReadFile(f.a.opts.Config)
	if string(before) != string(after) {
		t.Fatal("picking a folder changed config")
	}
}

func TestFolderCheckRefusesUnsafeAndUnwritableChoices(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	old := f.workspace().Storage
	parent := t.TempDir()
	busy := filepath.Join(parent, "busy")
	if e := os.Mkdir(busy, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(busy, "keep.txt"), []byte("keep"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, dest := range []string{"relative", old, filepath.Join(old, "child"), busy, "/dev/null/chatkeeper-unwritable"} {
		if _, e := f.a.checkArchiveFolder("fixture", dest); e == nil {
			t.Errorf("unsafe folder accepted: %s", dest)
		}
	}
	dest := filepath.Join(parent, "My 日本語 backups")
	if words, e := f.a.checkArchiveFolder("fixture", dest); e != nil || !strings.Contains(words, "free") || !strings.Contains(words, "needed") {
		t.Fatal(words, e)
	}
	if _, e := os.Stat(dest); !os.IsNotExist(e) {
		t.Fatal("checking created destination", e)
	}
}

func TestServerMoveFromBrowserWithSymlinkedDataRoot(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	f.a.opts.Mode = "server"
	root := StorageRoot(f.a.opts.Home, "server")
	if e := os.Remove(root); e != nil && !os.IsNotExist(e) {
		t.Fatal(e)
	}
	actual := t.TempDir()
	if e := os.Symlink(actual, root); e != nil {
		t.Fatal(e)
	}
	dest := filepath.Join(actual, "Backups")
	if _, e := f.a.checkArchiveFolder("fixture", dest); e != nil {
		t.Fatal("browser validation refused", e)
	}
	if _, e := f.a.moveArchive(context.Background(), "fixture", dest); e != nil {
		t.Fatal("validated browser folder could not be used", e)
	}
	if got := f.workspace().Storage; got != dest {
		t.Fatal("configuration did not switch", got)
	}
}

func TestFolderCheckRefusesReadOnlyStagingParent(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	parent := t.TempDir()
	dest := filepath.Join(parent, "Backups")
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(parent, 0700)
	probe, err := os.CreateTemp(dest, "writable-")
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()
	os.Remove(probe.Name())
	before, err := os.ReadFile(f.a.opts.Config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.checkArchiveFolder("fixture", dest); err == nil || !strings.Contains(err.Error(), "parent folder") {
		t.Fatalf("expected plain parent-folder refusal, got %v", err)
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != 0 {
		t.Fatalf("copy started: %v %v", entries, err)
	}
	after, err := os.ReadFile(f.a.opts.Config)
	if err != nil || string(before) != string(after) {
		t.Fatal("validation changed settings", err)
	}
}
