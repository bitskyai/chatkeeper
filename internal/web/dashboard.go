package web

import (
	"encoding/json"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http"
	"net/url"

	"sort"

	"time"
)

func (a *App) dashboard(w http.ResponseWriter, r *http.Request, csrf string, settings bool) {
	kind := "dashboard"
	title := "Your threads, kept safe"
	if settings {
		kind = "settings"
		title = "Settings"
	}
	pg := page{Simple: !settings, Title: title, Kind: kind, CSRF: csrf, Error: a.Manager.Failure(), Managed: !config.Writable(a.opts.Config), ConfigPath: a.opts.Config}
	if !settings && pg.Error != "" {
		pg.Error = "ChatKeeper could not load its settings. Open Logs for details."
	}
	for _, running := range a.Manager.List() {
		health := running.Runtime.Health()
		now := time.Now()
		ws := running.Entry.Workspace
		wr := workspaceRow{ID: ws.ID, LastCapture: at(health.LastCapture, now), Paused: running.Paused, CSRF: csrf, Platform: running.Entry.Plugin.Manifest().Name}
		if settings {
			wr.State, wr.Transport = health.State, transportLabel(running)
			if running.Paused {
				wr.State = "paused"
			}
			if _, ok := running.Entry.Plugin.(pluginapi.ActionSetup); ok {
				wr.WorkflowSteps = "Integrations"
			}
			wr.Fields = schemaFields(running.Entry.Plugin.CredentialSchema())
			var raw map[string]any
			_ = json.Unmarshal(ws.Settings, &raw)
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
			wr.Storage = ws.Storage
			pg.Workspaces = append(pg.Workspaces, wr)
			if pg.Managed {
				b, _ := json.MarshalIndent(raw, "", "  ")
				pg.YAML += string(b) + "\n"
			}
			continue
		}
		// Home reads only what is stored here: the probe and the facts ask
		// the plugin's snapshot, never the platform, and nothing waits.
		probe := a.probe(running)
		var facts pluginapi.WorkspaceFacts
		if reader, ok := running.Entry.Plugin.(pluginapi.FactReader); ok {
			facts = a.factsNow(r.Context(), factSource{ws: ws, env: a.factEnv(running.Entry), reader: reader})
		}
		dir := a.cachedDirectory(r.Context(), running.Entry, -1)
		wr.Sentence = a.sentence(running, dir, probe.access)
		wr.Problems = a.problems(running, probe, csrf, facts.Capabilities)
		wr.Status = a.status(running, probe, wr.Problems, facts)
		wr.Recent = a.recentRows(r.Context(), running, 10)
		wr.RulesURL = "/workflow?" + url.Values{"workspace": {ws.ID}}.Encode()
		pg.Workspaces = append(pg.Workspaces, wr)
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

// redirectToRules sends a page Rules replaced to the workspace's Rules.
func redirectToRules(w http.ResponseWriter, r *http.Request) {
	target := "/workflow"
	if id := r.FormValue("workspace"); id != "" {
		target += "?" + url.Values{"workspace": {id}}.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
