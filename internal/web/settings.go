package web

import (
	"context"
	"encoding/json"
	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (a *App) dashboard(w http.ResponseWriter, r *http.Request, csrf string, settings bool) {
	kind := "dashboard"
	title := "Your threads, kept safe"
	if settings {
		kind = "settings"
		title = "Settings"
	}
	pg := page{Title: title, Kind: kind, CSRF: csrf, Error: a.Manager.Failure(), Managed: !config.Writable(a.opts.Config), Rows: a.archiveRows(""), ConfigPath: a.opts.Config}
	for _, running := range a.Manager.List() {
		health := running.Runtime.Health()
		transport := transportLabel(running)
		state := health.State
		if running.Paused {
			state = "paused"
		} else if running.Suspended {
			state = "Paused for cleanup"
		}
		errText := health.ErrorClass
		if health.ErrorClass != "" && health.LastError != "" {
			errText += ": " + health.LastError
		}
		now := time.Now()
		wr := workspaceRow{ID: running.Entry.Workspace.ID, State: state, Error: errText, Transport: transport, LastCapture: at(health.LastCapture, now), Paused: running.Paused, CSRF: csrf}
		list := running.Runtime.Activity()
		if len(list) > 20 {
			list = list[:20]
		}
		wr.Activity = activityRows(list, now)
		if _, ok := running.Entry.Plugin.(pluginapi.CleanupConfigurator); ok {
			wr.CleanupTitle = "Delete from " + running.Entry.Plugin.Manifest().Name + " after archiving"
		}
		if _, ok := running.Entry.Plugin.(pluginapi.ActionSetup); ok {
			wr.WorkflowSteps = "Built-in workflow"
			if !running.Entry.Workspace.Builtin() {
				wr.WorkflowSteps = "Workflow Builder steps"
			}
		}
		wr.Pipeline = a.pipeline(running)
		wr.Runs = a.recentRuns(r.Context(), running, 10)
		wr.Check = a.checkPanel(r.Context(), running)
		wr.Upgrades = a.upgradeLinks(running)
		wr.Fields = schemaFields(running.Entry.Plugin.CredentialSchema())
		var raw map[string]any
		_ = json.Unmarshal(running.Entry.Workspace.Settings, &raw)
		for i, f := range wr.Fields {
			name := credentialReference(running.Entry.Plugin, raw, f.Name)
			value, source, _ := a.Secrets.Get(name)
			if value != "" {
				wr.Fields[i].Description = "Set · " + source
			} else {
				wr.Fields[i].Description = "Not set"
			}
			wr.Fields[i].Required = false
		}
		pg.Workspaces = append(pg.Workspaces, wr)
		if pg.Managed {
			b, _ := json.MarshalIndent(raw, "", "  ")
			pg.YAML += string(b) + "\n"
		}
	}
	for _, p := range pluginapi.Plugins() {
		pg.Cards = append(pg.Cards, card{ID: p.Manifest().ID, Name: p.Manifest().Name, Ready: len(p.SetupFlow()) > 0})
		if settings {
			if c := newHelper(p).permissions(p); c != nil {
				pg.PermCards = append(pg.PermCards, c)
			}
		}
	}
	sort.Slice(pg.Workspaces, func(i, j int) bool { return pg.Workspaces[i].ID < pg.Workspaces[j].ID })
	a.render(w, pg)
}
func (a *App) settings(w http.ResponseWriter, r *http.Request, csrf string) {
	if r.URL.Path == "/settings/cleanup" {
		a.cleanupSettings(w, r, csrf, false)
		return
	}
	if r.URL.Path == "/settings/workflow" {
		a.workflowSettings(w, r, csrf)
		return
	}
	if r.URL.Path == "/settings/check" && r.Method == "GET" {
		running := a.running(r.FormValue("workspace"))
		if running == nil {
			http.NotFound(w, r)
			return
		}
		a.renderCheckPanel(w, r, running)
		return
	}
	if r.URL.Path == "/settings/upgrade" {
		a.upgrade(w, r, csrf)
		return
	}
	if r.Method == "GET" {
		a.dashboard(w, r, csrf, true)
		return
	}
	if r.Method != "POST" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch r.URL.Path {
	case "/settings/password":
		a.authMu.Lock()
		defer a.authMu.Unlock()
		if e := a.savePassword(r.FormValue("password")); e != nil {
			http.Error(w, e.Error(), http.StatusBadRequest)
			return
		}
		_, _ = a.db.Exec("DELETE FROM sessions")
		a.mu.Lock()
		a.wizards = map[string]*wizard{}
		a.mu.Unlock()
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	case "/settings/check":
		id := r.FormValue("workspace")
		running := a.running(id)
		if running == nil {
			http.NotFound(w, r)
			return
		}
		a.startCheck(id)
		if r.Header.Get("HX-Request") == "true" {
			a.renderCheckPanel(w, r, running)
			return
		}
		back := "/"
		if strings.HasPrefix(r.Referer(), "http") && strings.Contains(r.Referer(), "/settings/") {
			back = "/settings/"
		}
		http.Redirect(w, r, back+"#workspace-"+id, http.StatusSeeOther)
		return
	case "/settings/remove", "/settings/pause", "/settings/credentials":
		id := r.FormValue("workspace")
		var found bool
		for _, running := range a.Manager.List() {
			if running.Entry.Workspace.ID != id {
				continue
			}
			found = true
			if !config.Writable(a.opts.Config) {
				http.Error(w, "Configuration is managed; apply changes in YAML", http.StatusConflict)
				return
			}
			switch r.URL.Path {
			case "/settings/remove":
				if config.Update(a.opts.Config, id, nil) != nil {
					http.Error(w, "Cannot update configuration", http.StatusBadRequest)
					return
				}
				_, _ = a.db.Exec("DELETE FROM workspace_flags WHERE workspace=?", id)
				a.Manager.SetPaused(id, false)
			case "/settings/pause":
				if a.Manager.Pause(id) != nil {
					http.Error(w, "Cannot pause workspace", http.StatusBadRequest)
					return
				}
				for _, current := range a.Manager.List() {
					if current.Entry.Workspace.ID == id {
						_, _ = a.db.Exec("INSERT OR REPLACE INTO workspace_flags(workspace,paused) VALUES(?,?)", id, current.Paused)
					}
				}
			case "/settings/credentials":
				var raw map[string]any
				_ = json.Unmarshal(running.Entry.Workspace.Settings, &raw)
				for _, f := range schemaFields(running.Entry.Plugin.CredentialSchema()) {
					if v := r.FormValue(f.Name); v != "" {
						name := credentialReference(running.Entry.Plugin, raw, f.Name)
						if name == "" || a.Secrets.Set(name, v) != nil {
							http.Error(w, "Credential rotation failed. Environment credentials must be changed on the host.", http.StatusBadRequest)
							return
						}
					}
				}
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		if a.Manager.Reload() != nil {
			http.Error(w, "Configuration reload failed; previous configuration retained", http.StatusBadRequest)
			return
		}
	case "/settings/reload":
		if a.Manager.Reload() != nil {
			http.Error(w, "Invalid configuration; running configuration retained", http.StatusBadRequest)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/settings/", http.StatusSeeOther)
}

// DataRoot is the server-side boundary for browser-selected archive locations.
func (a *App) DataRoot() string { return filepath.Join(a.opts.Home, "data") }

// ConfiguredMode resolves environment defaults without putting deployment logic in templates.
func ConfiguredMode(explicit, host string) string {
	if explicit != "" {
		return explicit
	}
	if v := os.Getenv("CHATKEEPER_MODE"); v != "" {
		return v
	}
	if config.Loopback(strings.TrimSpace(host)) {
		return "desktop"
	}
	return "server"
}

func credentialReference(p pluginapi.Plugin, raw map[string]any, key string) string {
	if v, ok := raw[key+"_env"].(string); ok {
		return v
	}
	var cs struct {
		Properties map[string]struct {
			Env string `json:"x-env-default"`
		}
	}
	_ = json.Unmarshal(p.CredentialSchema(), &cs)
	return cs.Properties[key].Env
}

func (a *App) running(id string) *app.Running {
	for _, running := range a.Manager.List() {
		if running.Entry.Workspace.ID == id {
			return running
		}
	}
	return nil
}

// checkTimeout bounds one Check now; it runs in the background, so leaving
// the page does not cancel it.
var checkTimeout = 10 * time.Minute

// startCheck runs Check now in the background unless one is running.
func (a *App) startCheck(id string) {
	a.reportMu.Lock()
	if c := a.checks[id]; c != nil && c.running {
		a.reportMu.Unlock()
		return
	}
	state := &checkState{running: true, started: time.Now()}
	if old := a.checks[id]; old != nil {
		state.report = old.report
	}
	a.checks[id] = state
	a.reportMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, checkTimeout)
		report := a.Manager.CheckNow(ctx, id)
		cancel()
		a.reportMu.Lock()
		state.running, state.report = false, &report
		a.reportMu.Unlock()
	}()
}

// checkPanel is the workspace's Check now state, or nil before the first.
func (a *App) checkPanel(ctx context.Context, running *app.Running) *checkView {
	a.reportMu.Lock()
	c := a.checks[running.Entry.Workspace.ID]
	var state checkState
	if c != nil {
		state = *c
	}
	a.reportMu.Unlock()
	if c == nil {
		return nil
	}
	report := state.report
	if state.running {
		report = nil
	}
	v := a.newCheckView(ctx, running, report, state.running, state.started)
	v.Workspace = running.Entry.Workspace.ID
	return v
}

func (a *App) renderCheckPanel(w http.ResponseWriter, r *http.Request, running *app.Running) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	v := a.checkPanel(r.Context(), running)
	if v == nil {
		v = &checkView{Workspace: running.Entry.Workspace.ID}
	}
	_ = adminPages.ExecuteTemplate(w, "checkpanel", v)
}
