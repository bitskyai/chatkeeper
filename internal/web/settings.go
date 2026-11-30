package web

import (
	"encoding/json"

	"github.com/bitskyai/chatkeeper/internal/config"

	"net/http"
)

func (a *App) settings(w http.ResponseWriter, r *http.Request, csrf string) {
	if r.URL.Path == "/settings/cleanup" || r.URL.Path == "/settings/workflow" {
		redirectToRules(w, r)
		return
	}
	// Settings > Integrations holds the platform automation mode; Advanced
	// holds Move archive and the export folder.
	if r.URL.Path == "/settings/integrations" || r.URL.Path == "/settings/builder" {
		a.builderSettings(w, r, csrf)
		return
	}
	if r.URL.Path == "/settings/advanced" {
		a.advancedSettings(w, r, csrf)
		return
	}
	if r.URL.Path == "/settings/connect" {
		a.connect(w, r, csrf)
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
		http.Redirect(w, r, "/activity#workspace-"+id, http.StatusSeeOther)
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
				saved := []string{}
				for _, f := range schemaFields(running.Entry.Plugin.CredentialSchema()) {
					if v := r.FormValue(f.Name); v != "" {
						name := credentialReference(running.Entry.Plugin, raw, f.Name)
						if name == "" || a.Secrets.Set(name, v) != nil {
							http.Error(w, "Credential rotation failed. Environment credentials must be changed on the host.", http.StatusBadRequest)
							return
						}
						saved = append(saved, f.Name)
					}
				}
				a.stepsOnWithLiveToken(running.Entry, saved)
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
