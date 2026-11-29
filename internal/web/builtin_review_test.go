//go:build !noslack && !windows

package web

import (
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Saving the settings, and moving the archive, work once trigger owners are
// configured (the POST builds the page without the member list).
func TestBuiltinSettingsWithTriggerOwners(t *testing.T) {
	f := newBuiltinFixture(t, "")
	send := f.session()
	csrf := csrfOf(t, send("GET", "/settings/integrations?workspace=fixture", nil).Body.String())
	form := url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "mode": {"builtin"}, "builtin_form": {"1"}, "trigger_reactions": {"white_check_mark"}, "match": {"any"}, "who": {"owner"}, "trigger_owners": {"UOWNER"}, "channels": {"CFIXTURE"}, "save_format": {"markdown"}, "undo_minutes": {"0"}, "action": {"save"}}
	for i := range 2 { // the second save runs with owners already configured
		if w := send("POST", "/settings/integrations", form); w.Code != http.StatusSeeOther {
			t.Fatal("save", i, w.Code, w.Body.String())
		}
		f.waitConnected()
	}
	if got := f.workspace().Trigger.Owners; len(got) != 1 || got[0] != "UOWNER" {
		t.Fatal("owners not saved", got)
	}
	// An invalid save re-renders the form with the posted owners.
	bad := url.Values{}
	for k, v := range form {
		bad[k] = v
	}
	bad["save_folder"] = []string{"../outside"}
	if w := send("POST", "/settings/integrations", bad); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "UOWNER") {
		t.Fatal("invalid save", w.Code)
	}
	dest := filepath.Join(f.home, "moved", "archive")
	if w := send("POST", "/settings/integrations", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"move_archive"}, "archive_path": {dest}}); w.Code != http.StatusSeeOther {
		t.Fatal("move", w.Code, w.Body.String())
	}
}

// A delete that became due under one configuration never runs under
// another: switching to workflow-builder mode or turning Delete off after
// the job started calls it off.
func TestBuiltinDeleteRevalidatesConfig(t *testing.T) {
	for name, next := range map[string]string{
		"builder mode": `{mode: builder, delete: {enabled: true, undo_minutes: 0.05}}`,
		"delete off":   `{delete: {enabled: false}}`,
		"undo changed": `{delete: {enabled: true, undo_minutes: 30}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0.05}}`)
			f.react("white_check_mark", "UOWNER", true)
			f.react("wastebasket", "UOWNER", true)
			f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
			// The settings change on disk while the job holds the old ones;
			// the delete's capture suspension loads them.
			f.writeConfig(next)
			r := f.waitRun("called off", func(r *runState) bool {
				s := r.Steps[stepDelete]
				if name == "undo changed" { // re-armed with the new window
					return s != nil && s.Status == statusScheduled && s.Due > time.Now().Add(20*time.Minute).Unix()
				}
				return s != nil && s.Status == statusWaiting && strings.Contains(s.Error, "settings changed")
			})
			time.Sleep(300 * time.Millisecond)
			if n := f.fake.Calls("chat.delete"); n != 0 {
				t.Fatal("deleted under changed settings", n, r.Steps[stepDelete])
			}
		})
	}
}

// Replies that the final refresh before a delete captures are written to the
// saved file before anything is deleted, so the export matches what was
// deleted.
func TestBuiltinDeleteExportsFinalSnapshot(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, delete: {enabled: true, undo_minutes: 0.05}}`)
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	r := f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	path := r.Steps[stepSave].Path
	if b, _ := os.ReadFile(path); r.Steps[stepSave].Status != statusDone || strings.Contains(string(b), "late reply") {
		t.Fatal("save before the reply", r.Steps[stepSave])
	}
	// A reply arrives during the undo window, with no event.
	f.mu.Lock()
	f.replies = []pluginapi.Message{{"ts": "1000000000.000002", "thread_ts": builtinRoot, "user": "UBOT", "text": "late reply"}}
	f.mu.Unlock()
	r = f.waitRun("deleted", stepIs(stepDelete, statusDone))
	if f.fake.Calls("chat.delete") == 0 {
		t.Fatal("not deleted")
	}
	if files := f.exports(); len(files) != 1 || files[0] != path {
		t.Fatal("export files", files, path)
	}
	b, e := os.ReadFile(path)
	if e != nil || !strings.Contains(string(b), "late reply") {
		t.Fatal("deleted content missing from the saved file", e, string(b))
	}
	if r.Steps[stepSave].Path != path {
		t.Fatal("save path changed", r.Steps[stepSave])
	}
}

// Editing the root (its title) rewrites the same saved file instead of
// adding a second one, and removes copies an earlier build left under an
// older title.
func TestBuiltinSaveStableName(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}}`)
	f.react("white_check_mark", "UOWNER", true)
	r := f.waitRun("saved", stepIs(stepSave, statusDone))
	path, proof := r.Steps[stepSave].Path, r.Steps[stepSave].Proof
	legacy := filepath.Join(filepath.Dir(path), "2001-09-09 Older title "+builtinRoot+".md")
	other := filepath.Join(filepath.Dir(path), "2001-09-09 Other channel "+builtinRoot+".md")
	// legacy is an unchanged earlier copy ChatKeeper recorded as its own;
	// notes merely names the channel and is the user's.
	notes := filepath.Join(filepath.Dir(path), "2001-09-09 My notes "+builtinRoot+".md")
	_ = os.WriteFile(legacy, []byte("# Older title\nCFIXTURE "+builtinRoot), 0600)
	if e := f.a.recordExport("fixture", f.workspace().ExportDir, filepath.Base(legacy), builtinKey, digest([]byte("# Older title\nCFIXTURE "+builtinRoot))); e != nil {
		t.Fatal(e)
	}
	_ = os.WriteFile(notes, []byte("notes on CFIXTURE "+builtinRoot), 0600)
	_ = os.WriteFile(other, []byte("# Other\nCOTHER "+builtinRoot), 0600)
	f.mu.Lock()
	f.text = "Renamed release\nsecond line"
	f.mu.Unlock()
	f.react("inbox_tray", "UAUTHOR", true)
	r = f.waitRun("re-saved", func(r *runState) bool {
		s := r.Steps[stepSave]
		return s != nil && s.Status == statusDone && s.Proof != proof
	})
	if r.Steps[stepSave].Path != path {
		t.Fatal("re-save changed the file name", path, r.Steps[stepSave].Path)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "Renamed release") {
		t.Fatal("file not rewritten", string(b))
	}
	if _, e := os.Stat(legacy); !os.IsNotExist(e) {
		t.Fatal("legacy duplicate kept", e)
	}
	if _, e := os.Stat(other); e != nil {
		t.Fatal("another channel's file removed", e)
	}
	if _, e := os.Stat(notes); e != nil {
		t.Fatal("user notes naming the channel removed", e)
	}
	if files := f.exports(); len(files) != 3 {
		t.Fatal("export files", files)
	}
}

// A destination below a symlink to the current archive is refused even when
// the folders below the symlink do not exist yet.
func TestArchiveMoveSymlinkMissingParent(t *testing.T) {
	f := newBuiltinFixture(t, "")
	f.react("white_check_mark", "UOWNER", true)
	f.waitArchived()
	old := f.workspace().Storage
	link := filepath.Join(f.home, "link")
	if e := os.Symlink(old, link); e != nil {
		t.Fatal(e)
	}
	send := f.session()
	csrf := csrfOf(t, send("GET", "/settings/integrations?workspace=fixture", nil).Body.String())
	for _, dest := range []string{filepath.Join(link, "new", "archive"), filepath.Join(link, "archive2")} {
		w := send("POST", "/settings/integrations", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"move_archive"}, "archive_path": {dest}})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "outside the current archive folder") {
			t.Fatal("move into the archive through a symlink", dest, w.Code)
		}
	}
	if _, e := os.Stat(filepath.Join(old, "new")); !os.IsNotExist(e) {
		t.Fatal("folder created inside the current archive", e)
	}
	if f.workspace().Storage != old {
		t.Fatal("configuration switched")
	}
}

// Every copied folder and the destination's parent are synced before the
// configuration switches; a failed sync leaves the configuration alone.
func TestArchiveMoveSyncsBeforeSwitch(t *testing.T) {
	f := newBuiltinFixture(t, "")
	f.react("white_check_mark", "UOWNER", true)
	f.waitArchived()
	old := f.workspace().Storage
	send := f.session()
	csrf := csrfOf(t, send("GET", "/settings/integrations?workspace=fixture", nil).Body.String())
	move := func(dest string) int {
		return send("POST", "/settings/integrations", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"move_archive"}, "archive_path": {dest}}).Code
	}
	cfgPath := filepath.Join(f.home, "config.yaml")
	orig := syncDir
	t.Cleanup(func() { syncDir = orig })
	synced := []string{}
	failDest := ""
	syncDir = func(p string) error {
		if b, _ := os.ReadFile(cfgPath); strings.Contains(string(b), "moved") {
			t.Error("folder synced after the configuration switched", p)
		}
		synced = append(synced, p)
		if failDest != "" && p == filepath.Dir(failDest) {
			return os.ErrPermission
		}
		return orig(p)
	}
	failDest = filepath.Join(f.home, "failed", "archive")
	if code := move(failDest); code != http.StatusBadRequest {
		t.Fatal("move with a failed sync", code)
	}
	if _, e := os.Stat(failDest); !os.IsNotExist(e) || f.workspace().Storage != old {
		t.Fatal("failed sync left the move in place", e)
	}
	failDest, synced = "", nil
	dest := filepath.Join(f.home, "moved", "deep", "archive")
	if code := move(dest); code != http.StatusSeeOther {
		t.Fatal("move", code)
	}
	staged := 0
	for _, p := range synced {
		if strings.Contains(p, "chatkeeper-move") {
			staged++
		}
	}
	has := func(p string) bool {
		for _, s := range synced {
			if s == p {
				return true
			}
		}
		return false
	}
	if staged < 2 || !has(filepath.Dir(dest)) || !has(filepath.Join(f.home, "moved")) || !has(f.home) {
		t.Fatal("folders not synced", synced)
	}
	f.waitConnected()
	if f.workspace().Storage != dest {
		t.Fatal("configuration not switched")
	}
}
