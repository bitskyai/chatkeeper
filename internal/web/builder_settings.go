package web

import (
	"context"
	"encoding/json"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"net/http"
	"net/url"
	"strings"
)

// workflowSettingsPage is Settings > Integrations: the platform's
// automation steps.
type workflowSettingsPage struct {
	CSRF, Workspace, Error, Notice, Platform string
	ExportDir, DefaultExportDir              string
	Mode                                     string
	Enabled, Managed                         bool
	// DeleteOn: the delete step may delete (Delete is on in Rules).
	DeleteOn bool
	Problems []string
	Actions  []pluginapi.ActionSpec
	Guide    pluginapi.ActionGuide
	Help     []*helpView
	Perms    *permCard
	// Card is the state card; Panel the update-the-app panel under it, with
	// PanelWant what its Check again asks about and Confirm whether the
	// person has to say that the steps are in the app.
	Card      *builderCard
	Panel     pluginapi.AppUpdate
	PanelWant string
	Confirm   bool
	// How are the pictures behind "How to add a step".
	How []*helpView
}

// Card states: what stepsCard answers in Capability.Key.
const (
	builderNotAvailable = "not_available"
	builderPlanUnknown  = "plan_unknown"
	builderAdd          = "add_steps"
	builderAlmost       = "almost_ready"
	builderReady        = "ready"
	builderOff          = "off"
)

// stepsCard is the plugin's side of the card. Key is the state; Why the one
// sentence; FixLabel and FixURL the one fix (a FixURL beginning with https
// opens the platform). update is what to change in the platform's app, and
// note what the last run said. StepsAdded records that the person finished
// that update.
type stepsCard interface {
	StepsCard(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env) (card pluginapi.Capability, update pluginapi.AppUpdate, note string)
	StepsAdded(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env) error
}

// builderCard is the automation steps card on Settings and on its own
// page: at most eight lines in every state, always with the reason.
type builderCard struct {
	CSRF, Workspace, Platform, Title string
	State, Label, Why                string
	FixLabel, FixURL                 string
	External                         bool
	// Switch: the steps exist in the app, so running them can be turned
	// on and off. Enabled is its position.
	Switch, Enabled, Managed bool
	Steps, HowURL            string
	Note, RecheckURL         string
	// Return names the page the switch goes back to.
	Return string
	update pluginapi.AppUpdate
}

var builderLabels = map[string]string{
	builderNotAvailable: "Not available",
	builderPlanUnknown:  "Not known yet",
	"needs_token":       "Needs the App-Level Token",
	"not_connected":     "Not connected",
	builderAdd:          "Add the steps",
	builderAlmost:       "Almost ready",
	builderReady:        "● Ready",
	builderOff:          "Off",
}

// builderCardFor builds the card of one workspace; nil when its platform
// has no automation steps.
func (a *App) builderCardFor(ctx context.Context, entry config.Entry, csrf, back string) *builderCard {
	setup, ok := entry.Plugin.(pluginapi.ActionSetup)
	if !ok {
		return nil
	}
	ws := entry.Workspace
	self := "/settings/builder?" + url.Values{"workspace": {ws.ID}}.Encode()
	name := entry.Plugin.Manifest().Name
	c := &builderCard{CSRF: csrf, Workspace: ws.ID, Platform: name, Title: name + " Workflow Builder", Enabled: ws.WorkflowSteps, Managed: !config.Writable(a.opts.Config), Return: back}
	var titles []string
	for _, step := range setup.ActionSetup(pluginapi.Actions()).Steps {
		titles = append(titles, step.Title)
	}
	reporter, ok := entry.Plugin.(stepsCard)
	if !ok {
		// A platform that cannot tell: the switch alone.
		c.Switch, c.State, c.Why = true, builderReady, "Use ChatKeeper as steps inside your own "+name+" workflows."
		if !c.Enabled {
			c.State, c.Why = builderOff, "Workflow steps are off, so a "+name+" workflow that uses a ChatKeeper step stops with a message saying so."
		}
		c.Label, c.Steps = builderLabels[c.State], strings.Join(titles, " · ")
		return c
	}
	card, update, note := reporter.StepsCard(ctx, ws, a.factEnv(entry))
	c.State, c.Why, c.FixLabel, c.FixURL, c.update = card.Key, card.Why, card.FixLabel, card.FixURL, update
	c.External = strings.HasPrefix(c.FixURL, "https://")
	switch c.State {
	case builderAdd, builderPlanUnknown:
		// The panel is on the card's own page.
		c.FixURL = self + "#update"
	case builderAlmost, builderReady:
		c.Switch, c.Note, c.HowURL = true, note, self+"#how"
		if c.State == builderAlmost && note != "" {
			c.RecheckURL = self + "&panel=1#update"
		}
		if c.State == builderReady {
			c.Steps = strings.Join(titles, " · ")
		}
		if !c.Enabled {
			c.State, c.Note, c.RecheckURL, c.Steps, c.FixLabel, c.FixURL, c.HowURL = builderOff, "", "", "", "", "", ""
			c.Why = "Workflow steps are off, so a " + name + " workflow that uses a ChatKeeper step stops with a message saying so. Turn them on to use them."
		}
	}
	// Steps that are on can always be turned off, whatever else is missing.
	c.Switch = c.Switch || c.Enabled
	c.Label = builderLabels[c.State]
	return c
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

func (a *App) builderSettings(w http.ResponseWriter, r *http.Request, csrf string) {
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
	mode := ws.Workflow.Mode
	if mode == "" {
		mode = pluginapi.WorkflowBuiltin
	}
	pg := workflowSettingsPage{CSRF: csrf, Workspace: ws.ID, Platform: entry.Plugin.Manifest().Name, Mode: mode, Enabled: ws.WorkflowSteps, ExportDir: ws.ExportDir, DefaultExportDir: a.exportDir(pluginapi.Workspace{ID: ws.ID}), Managed: !config.Writable(a.opts.Config), Actions: pluginapi.Actions(), DeleteOn: ws.Cleanup.Enabled}
	pg.Guide = setup.ActionSetup(pluginapi.Actions())
	help := newHelper(entry.Plugin)
	pg.Help = help.views(pg.Guide.Help)
	pg.Perms = help.permissions(entry.Plugin)
	if len(pg.Guide.Steps) > 0 {
		pg.Actions = pg.Guide.Steps
	}
	for _, v := range pg.Help {
		// The three pictures: start a workflow, add the step, publish.
		if strings.HasSuffix(v.Key, ".new_workflow") || strings.HasSuffix(v.Key, ".add_step") || strings.HasSuffix(v.Key, ".publish") {
			pg.How = append(pg.How, v)
		}
	}
	card := func() {
		pg.Card = a.builderCardFor(r.Context(), *entry, csrf, "")
		if pg.Card == nil {
			return
		}
		pg.Panel, pg.PanelWant, pg.Confirm = pluginapi.AppUpdate{}, "", false
		switch {
		case pg.Card.State == builderPlanUnknown:
			pg.Panel, pg.PanelWant = pg.Card.update, pluginapi.WantPlan
		case pg.Card.State == builderAdd, pg.Card.State == builderAlmost && r.FormValue("panel") == "1":
			pg.Panel, pg.Confirm = pg.Card.update, !pg.Managed
		}
		if pg.Card.State == builderAdd || pg.Card.State == builderPlanUnknown {
			// Already here: the panel is right below.
			pg.Card.FixLabel, pg.Card.FixURL = "", ""
		}
	}
	render := func(status int) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_ = pages.ExecuteTemplate(w, "builder-settings", pg)
	}
	if r.Method == "POST" {
		if pg.Managed {
			http.Error(w, "Configuration is managed; update your YAML", http.StatusConflict)
			return
		}
		added := r.FormValue("action") == "steps_added"
		if added {
			// The person finished the update panel: the app carries the
			// steps now, and running them goes on at the same moment, or
			// the first run, which is the proof, would be refused.
			reporter, ok := entry.Plugin.(stepsCard)
			if !ok || reporter.StepsAdded(r.Context(), ws, a.factEnv(*entry)) != nil {
				pg.Error = "ChatKeeper could not record that. Try again."
				card()
				render(http.StatusBadRequest)
				return
			}
			a.forgetFacts(ws.ID)
			r.Form.Set("enabled", "true")
			r.Form.Del("mode")
		}
		raw, msg := a.workflowForm(r, *entry, &pg)
		if msg != "" {
			pg.Error = msg
			card()
			render(http.StatusBadRequest)
			return
		}
		if e := config.UpdateValidated(a.opts.Config, ws.ID, raw, func(path string) error { _, err := config.Load(path, false); return err }); e != nil {
			pg.Error = "These settings were not saved: the configuration did not validate. Check the reaction names and channel ids."
			card()
			render(http.StatusBadRequest)
			return
		}
		_ = a.Manager.Reload()
		a.reconcileBuiltin()
		if r.FormValue("return") == "settings" {
			http.Redirect(w, r, "/settings/#builder-"+url.PathEscape(ws.ID), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, r.URL.Path+"?workspace="+url.QueryEscape(ws.ID)+"&saved=1", http.StatusSeeOther)
		return
	}
	if r.FormValue("saved") == "1" {
		pg.Notice = "Saved."
	}
	card()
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
