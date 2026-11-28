package web

import (
	"encoding/json"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

var workflowSettingsTemplate = template.Must(template.ParseFS(templates, "templates/workflow-settings.html"))

type workflowSettingsPage struct {
	CSRF, Workspace, Error, Notice string
	ExportDir, DefaultExportDir    string
	Enabled, Managed               bool
	Problems                       []string
	Actions                        []pluginapi.ActionSpec
	Guide                          pluginapi.ActionGuide
}

// workflowProblems lists configuration that keeps steps from working.
func (a *App) workflowProblems(entry config.Entry) []string {
	if !entry.Plugin.Manifest().Capabilities.Realtime {
		return []string{"This platform has no live connection, so it cannot run workflow steps."}
	}
	for _, running := range a.Manager.List() {
		if running.Entry.Workspace.ID == entry.Workspace.ID {
			if h := running.Runtime.Health(); h.State == "running" && !h.Realtime {
				return []string{"Live events are not set up for this workspace. Steps arrive only over the live connection: add the app-level token from the dashboard first."}
			}
		}
	}
	return nil
}

func (a *App) workflowSettings(w http.ResponseWriter, r *http.Request, csrf string) {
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
	setup, ok := entry.Plugin.(pluginapi.ActionSetup)
	if !ok {
		http.Error(w, "This platform has no workflow steps", http.StatusConflict)
		return
	}
	ws := entry.Workspace
	pg := workflowSettingsPage{CSRF: csrf, Workspace: ws.ID, Enabled: ws.WorkflowSteps, ExportDir: ws.ExportDir, DefaultExportDir: a.exportDir(pluginapi.Workspace{ID: ws.ID}), Managed: !config.Writable(a.opts.Config), Actions: pluginapi.Actions(), Guide: setup.ActionSetup(pluginapi.Actions())}
	// Help steps mark labels with ** for the shared "?" renderer; plain here.
	help := []pluginapi.ActionHelp{}
	for _, h := range pg.Guide.Help {
		steps := []string{}
		for _, step := range h.Steps {
			steps = append(steps, strings.ReplaceAll(step, "**", ""))
		}
		h.Steps = steps
		help = append(help, h)
	}
	pg.Guide.Help = help
	if len(pg.Guide.Steps) > 0 {
		pg.Actions = pg.Guide.Steps
	}
	if r.Method == "POST" {
		if pg.Managed {
			http.Error(w, "Configuration is managed; update your YAML", http.StatusConflict)
			return
		}
		var raw map[string]any
		_ = json.Unmarshal(ws.Settings, &raw)
		raw["workflow_steps"] = r.FormValue("enabled") == "true"
		delete(raw, "export_dir")
		if dir := strings.TrimSpace(r.FormValue("export_dir")); dir != "" {
			if !filepath.IsAbs(dir) {
				pg.Error = "The export folder must be an absolute path, for example " + pg.DefaultExportDir
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusBadRequest)
				_ = workflowSettingsTemplate.ExecuteTemplate(w, "workflow-settings", pg)
				return
			}
			raw["export_dir"] = filepath.Clean(dir)
		}
		if e := config.UpdateValidated(a.opts.Config, ws.ID, raw, func(path string) error { _, err := config.Load(path, false); return err }); e != nil {
			http.Error(w, "Cannot update configuration", http.StatusConflict)
			return
		}
		_ = a.Manager.Reload()
		http.Redirect(w, r, "/settings/workflow?workspace="+url.QueryEscape(ws.ID)+"&saved=1", http.StatusSeeOther)
		return
	}
	if r.FormValue("saved") == "1" {
		pg.Notice = "Saved."
	}
	if pg.Enabled {
		pg.Problems = a.workflowProblems(*entry)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = workflowSettingsTemplate.ExecuteTemplate(w, "workflow-settings", pg)
}
