package web

import (
	"context"
	"encoding/json"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var workflowSettingsTemplate = template.Must(template.Must(adminPages.Clone()).ParseFS(templates, "templates/workflow-settings.html"))

type workflowSettingsPage struct {
	CSRF, Workspace, Error, Notice, Platform string
	ExportDir, DefaultExportDir              string
	Mode                                     string
	Enabled, Managed                         bool
	// DeleteOn: the delete step may delete (Delete is on in Rules).
	DeleteOn             bool
	Advanced             bool
	Problems             []string
	Actions              []pluginapi.ActionSpec
	Guide                pluginapi.ActionGuide
	Help                 []*helpView
	Perms                *permCard
	Storage, ArchivePath string
}

// personLabel never shows an empty handle such as "Name (@)" nor a raw id:
// an unnamed member is "a member" (the id is the choice's tooltip).
func personLabel(label, id string) string {
	label = strings.TrimSpace(strings.ReplaceAll(label, "(@)", ""))
	if label == "" || label == "@" || label == id {
		return "a member"
	}
	return label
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
	if !ok && r.URL.Path != "/settings/advanced" {
		http.Error(w, "This platform has no workflow steps", http.StatusConflict)
		return
	}
	ws := entry.Workspace
	mode := ws.Workflow.Mode
	if mode == "" {
		mode = pluginapi.WorkflowBuiltin
	}
	pg := workflowSettingsPage{CSRF: csrf, Workspace: ws.ID, Platform: entry.Plugin.Manifest().Name, Mode: mode, Enabled: ws.WorkflowSteps, ExportDir: ws.ExportDir, DefaultExportDir: a.exportDir(pluginapi.Workspace{ID: ws.ID}), Managed: !config.Writable(a.opts.Config), Actions: pluginapi.Actions(), Advanced: r.URL.Path == "/settings/advanced", Storage: ws.Storage, DeleteOn: ws.Cleanup.Enabled}
	if ok {
		pg.Guide = setup.ActionSetup(pluginapi.Actions())
	}
	help := newHelper(entry.Plugin)
	pg.Help = help.views(pg.Guide.Help)
	pg.Perms = help.permissions(entry.Plugin)
	if len(pg.Guide.Steps) > 0 {
		pg.Actions = pg.Guide.Steps
	}
	render := func(status int) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_ = workflowSettingsTemplate.ExecuteTemplate(w, "workflow-settings", pg)
	}
	if r.Method == "POST" {
		if pg.Managed {
			http.Error(w, "Configuration is managed; update your YAML", http.StatusConflict)
			return
		}
		if pg.Advanced && r.FormValue("action") == "move_archive" {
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
		raw, msg := a.workflowForm(r, *entry, &pg)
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
	if r.FormValue("saved") == "1" {
		pg.Notice = "Saved."
	}
	if n := r.FormValue("moved"); n != "" {
		pg.Notice = "Archive moved: " + n + " threads copied and verified. The old folder " + r.FormValue("old") + " was kept; delete it after you check the archive."
	}
	if pg.Enabled {
		pg.Problems = a.workflowProblems(*entry)
	}
	render(http.StatusOK)
}

// workflowForm turns the posted form into the workspace's configuration,
// or returns a message saying what to fix. The page keeps the posted values.
func (a *App) workflowForm(r *http.Request, entry config.Entry, pg *workflowSettingsPage) (map[string]any, string) {
	ws := entry.Workspace
	var raw map[string]any
	_ = json.Unmarshal(ws.Settings, &raw)
	if pg.Advanced {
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
	wf, _ := raw["workflow"].(map[string]any)
	if wf == nil {
		wf = map[string]any{}
	}
	mode, steps := r.FormValue("mode"), r.FormValue("enabled") == "true"
	if mode == "" {
		// "Run workflow steps" runs them beside the rule; turning them
		// off also ends steps instead of the rule.
		mode = ws.Workflow.Mode
		if !steps || mode == "" {
			mode = pluginapi.WorkflowBuiltin
		}
	} else {
		steps = mode == pluginapi.WorkflowBuilder
	}
	if mode != pluginapi.WorkflowBuiltin && mode != pluginapi.WorkflowBuilder {
		return nil, "Choose a workflow mode."
	}
	pg.Mode, pg.Enabled = mode, steps
	raw["workflow_steps"] = steps
	// Remember a switch-off so a later app token does not undo it.
	if steps {
		delete(wf, "steps_off")
	} else {
		wf["steps_off"] = true
	}
	// Switching to the built-in steps never turns their Delete on: that
	// needs the consent on Rules and starts a new delete epoch there.
	if del, ok := wf["delete"].(map[string]any); ok && mode == pluginapi.WorkflowBuiltin && !ws.Builtin() {
		del["enabled"] = false
	}
	wf["mode"] = mode
	raw["workflow"] = wf
	return raw, ""
}
