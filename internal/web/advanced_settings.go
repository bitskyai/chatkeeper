package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// advancedSettingsPage is Settings > Advanced: the export folder and
// Move archive.
type advancedSettingsPage struct {
	CSRF, Workspace, Error, Notice string
	ExportDir, DefaultExportDir    string
	Managed                        bool
	Problems                       []string
	Storage, ArchivePath           string
	FolderCheck                    string
}

func (a *App) advancedSettings(w http.ResponseWriter, r *http.Request, csrf string) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg, e := config.Load(a.opts.Config, false)
	if e != nil {
		http.Error(w, "Cannot load workspace configuration", http.StatusConflict)
		return
	}
	var entry *config.Entry
	for i := range cfg.Workspaces {
		if cfg.Workspaces[i].Workspace.ID == r.FormValue("workspace") {
			entry = &cfg.Workspaces[i]
		}
	}
	if entry == nil {
		http.NotFound(w, r)
		return
	}
	ws := entry.Workspace
	pg := advancedSettingsPage{CSRF: csrf, Workspace: ws.ID, ExportDir: ws.ExportDir, DefaultExportDir: a.exportDir(pluginapi.Workspace{ID: ws.ID}), Managed: !config.Writable(a.opts.Config), Storage: ws.Storage}
	render := func(status int) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_ = pages.ExecuteTemplate(w, "advanced-settings", pg)
	}
	if r.Method == "POST" {
		if pg.Managed {
			http.Error(w, "Configuration is managed; update your YAML", http.StatusConflict)
			return
		}
		if r.FormValue("action") == "move_archive" {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
			n, e := a.moveArchive(ctx, ws.ID, r.FormValue("archive_path"))
			cancel()
			if e != nil {
				pg.Error, pg.ArchivePath = "Archive not moved: "+e.Error(), r.FormValue("archive_path")
				render(http.StatusBadRequest)
				return
			}
			q := url.Values{"workspace": {ws.ID}, "moved": {strconv.Itoa(n)}, "old": {ws.Storage}}
			http.Redirect(w, r, r.URL.Path+"?"+q.Encode(), http.StatusSeeOther)
			return
		}
		raw, msg := advancedForm(r, *entry)
		if msg != "" {
			pg.Error = msg
			render(http.StatusBadRequest)
			return
		}
		if e := config.UpdateValidated(a.opts.Config, ws.ID, raw, func(path string) error { _, err := config.Load(path, false); return err }); e != nil {
			pg.Error = "These settings were not saved: the configuration did not validate. Check the reaction names and channel ids."
			render(http.StatusBadRequest)
			return
		}
		_ = a.Manager.Reload()
		a.reconcileBuiltin()
		http.Redirect(w, r, r.URL.Path+"?workspace="+url.QueryEscape(ws.ID)+"&saved=1", http.StatusSeeOther)
		return
	}
	if selected := r.FormValue("selected"); selected != "" {
		pg.ArchivePath = selected
		pg.FolderCheck, e = a.checkArchiveFolder(ws.ID, selected)
		if e != nil {
			pg.Error = e.Error()
		}
	}
	if r.FormValue("saved") == "1" {
		pg.Notice = "Saved."
	}
	if n := r.FormValue("moved"); n != "" {
		pg.Notice = "Archive moved: " + n + " threads copied and verified. The old folder " + r.FormValue("old") + " was kept; delete it after you check the archive."
	}
	if ws.WorkflowSteps {
		pg.Problems = a.workflowProblems(*entry)
	}
	render(http.StatusOK)
}

// advancedForm turns the posted form into the workspace's configuration,
// or returns a message saying what to fix.
func advancedForm(r *http.Request, entry config.Entry) (map[string]any, string) {
	var raw map[string]any
	_ = json.Unmarshal(entry.Workspace.Settings, &raw)
	dir := strings.TrimSpace(r.FormValue("export_dir"))
	if dir != "" && !filepath.IsAbs(dir) {
		return nil, "The export folder must be an absolute path."
	}
	if dir == "" {
		delete(raw, "export_dir")
	} else {
		raw["export_dir"] = filepath.Clean(dir)
	}
	return raw, ""
}
