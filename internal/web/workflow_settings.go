package web

import (
	"context"
	"encoding/json"
	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var workflowSettingsTemplate = template.Must(template.Must(adminPages.Clone()).ParseFS(templates, "templates/workflow-settings.html"))

// gate is one delete precondition shown next to the Delete step.
type gate struct {
	Label string
	OK    bool
}

type workflowSettingsPage struct {
	CSRF, Workspace, Error, Notice, Platform string
	ExportDir, DefaultExportDir              string
	Mode                                     string
	Enabled, Managed                         bool
	Problems                                 []string
	Actions                                  []pluginapi.ActionSpec
	Guide                                    pluginapi.ActionGuide
	Help                                     []*helpView
	BuiltinHelp                              map[string]*helpView
	Perms                                    *permCard
	// Built-in workflow.
	Storage, ArchivePath       string
	Reactions, Owners          field
	Match, Who, Channels       string
	SaveEnabled                bool
	SaveFormat, SaveFolder     string
	NotifyEnabled, NotifyReply bool
	NotifyReaction, Undo       string
	DeleteEnabled              bool
	Gates                      []gate
	Runs                       []runRow
	AutoChannels               bool
	ChannelChoices             []channelChoice
	// Brake is how many threads were queued when deletes paused (0: none).
	Brake int
	// ScopeNote says where reactions are seen when that is limited.
	ScopeNote    string
	ImageOrigins string
	Formats      []string
	Steps        []string
}

// channelChoice is one channel in the trigger's channel picker.
type channelChoice struct {
	ID, Label, Title string
	Member, Selected bool
}

// channelPicker lists the plugin's channels, then any configured channel the
// plugin did not return, labelled from the capture's name cache.
func channelPicker(options []pluginapi.Choice, selected []string, running *app.Running) []channelChoice {
	chosen := map[string]bool{}
	for _, id := range selected {
		chosen[id] = true
	}
	out := []channelChoice{}
	seen := map[string]bool{}
	for _, o := range options {
		if o.ID == "" || seen[o.ID] {
			continue
		}
		seen[o.ID] = true
		label := o.Label
		if label == "" || label == o.ID {
			label = channelLabel(running, o.ID)
		}
		out = append(out, channelChoice{ID: o.ID, Label: label, Title: channelTitle(o.ID), Member: o.Group == "member", Selected: chosen[o.ID]})
	}
	for _, id := range selected {
		if !seen[id] {
			seen[id] = true
			// Not listed by the platform: a private channel the app cannot
			// see (or one since removed), unless the runtime knows its name.
			label := channelLabel(running, id)
			if label == "a channel" {
				label = "private channel"
			}
			out = append(out, channelChoice{ID: id, Label: label, Title: channelTitle(id), Member: true, Selected: true})
		}
	}
	return out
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

func splitList(s string) []string {
	out := []string{}
	for _, v := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' }) {
		v = strings.Trim(v, ":")
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// fillBuiltin sets the built-in workflow fields from the workspace.
func (a *App) fillBuiltin(pg *workflowSettingsPage, entry config.Entry, setup pluginapi.CleanupSetup) {
	ws := entry.Workspace
	wf := ws.Workflow
	pg.Storage = ws.Storage
	pg.Reactions = field{Name: "trigger_reactions", Title: "Trigger reactions", Widget: "reaction-picker", Value: strings.Join(ws.Trigger.Reactions, ","), Options: setup.Reactions}
	members := make([]pluginapi.Choice, 0, len(setup.Members))
	for _, m := range setup.Members {
		m.Label, m.Title = personLabel(m.Label, m.ID), "Member id "+m.ID
		members = append(members, m)
	}
	pg.Owners = field{Name: "trigger_owners", Title: "Owners (when only owners may trigger)", Multiple: true, Options: members, Selected: map[string]bool{}}
	if len(setup.Members) == 0 {
		pg.Owners = field{Name: "trigger_owners", Title: "Owner ids (comma separated; when only owners may trigger)", Type: "text", Value: strings.Join(ws.Trigger.Owners, ","), Selected: map[string]bool{}}
	}
	for _, id := range ws.Trigger.Owners {
		pg.Owners.Selected[id] = true
	}
	pg.Match = matchMode(ws.Trigger)
	pg.Who = ws.Trigger.Who
	pg.Channels = "auto"
	if !ws.AutoChannels {
		pg.Channels = strings.Join(ws.Channels, ", ")
	}
	running := a.running(ws.ID)
	if running == nil {
		running = &app.Running{Entry: entry}
	}
	pg.AutoChannels = ws.AutoChannels
	pg.ChannelChoices = channelPicker(setup.Channels, ws.Channels, running)
	pg.SaveEnabled, pg.SaveFormat, pg.SaveFolder = wf.SaveFile.Enabled, wf.SaveFile.Format, wf.SaveFile.Folder
	pg.NotifyEnabled, pg.NotifyReaction, pg.NotifyReply = wf.Notify.Enabled, wf.Notify.Reaction, wf.Notify.Reply
	pg.DeleteEnabled, pg.Undo = wf.Delete.Enabled, strconv.FormatFloat(wf.Delete.Undo.Minutes(), 'f', -1, 64)
	approval := ws.CleanupApproval()
	token, _, _ := a.Secrets.Get(ws.Cleanup.TokenEnv)
	pg.Gates = []gate{
		{"Cleanup turned on", ws.Cleanup.Enabled},
		{"Cleanup owners chosen", len(approval.Owners) > 0},
		{"Delete-approval reaction set" + reactionList(approval.Reactions), len(approval.Reactions) > 0},
		{"Deletion credential saved", token != ""},
	}
	pg.Runs = a.recentRuns(a.ctx, running, 20)
	for i := range pg.Runs {
		if pg.Runs[i].Pending {
			pg.Runs[i].Actions = &runActions{CSRF: pg.CSRF, Workspace: ws.ID, Platform: pg.Platform}
		}
	}
	if tripped, n := a.brake(ws.ID); tripped {
		pg.Brake = max(n, 1)
	}
	if scope, ok := entry.Plugin.(pluginapi.TriggerScope); ok {
		realtime := running.Runtime != nil && running.Runtime.Health().Realtime
		if anywhere, note := scope.TriggerScope(realtime); !anywhere {
			pg.ScopeNote = note
		}
	}
}

func reactionList(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return " (:" + strings.Join(names, ":, :") + ":)"
}

// matchMode is the trigger's effective match mode.
func matchMode(t pluginapi.Trigger) string {
	if core.MatchAny(t) {
		return "any"
	}
	return "all"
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
	mode := ws.Workflow.Mode
	if mode == "" {
		mode = pluginapi.WorkflowBuiltin
	}
	pg := workflowSettingsPage{CSRF: csrf, Workspace: ws.ID, Platform: entry.Plugin.Manifest().Name, Mode: mode, Enabled: ws.WorkflowSteps, ExportDir: ws.ExportDir, DefaultExportDir: a.exportDir(pluginapi.Workspace{ID: ws.ID}), Managed: !config.Writable(a.opts.Config), Actions: pluginapi.Actions(), Guide: setup.ActionSetup(pluginapi.Actions()), BuiltinHelp: map[string]*helpView{}, Formats: []string{pluginapi.FormatMarkdown, pluginapi.FormatJSON, pluginapi.FormatText}}
	// "builtin.*" topics belong to the built-in workflow form; the rest are
	// the Workflow Builder "?" row.
	help := newHelper(entry.Plugin)
	builder := []string{}
	for _, k := range pg.Guide.Help {
		if name, ok := strings.CutPrefix(k, "builtin."); ok {
			pg.BuiltinHelp[name] = help.view(k)
			continue
		}
		builder = append(builder, k)
	}
	pg.Help = help.views(builder)
	pg.Perms = help.permissions(entry.Plugin)
	if len(pg.Guide.Steps) > 0 {
		pg.Actions = pg.Guide.Steps
	}
	var choices pluginapi.CleanupSetup
	if provider, ok := entry.Plugin.(pluginapi.CleanupConfigurator); ok && r.Method == "GET" {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		env := pluginapi.Env{Credentials: pluginapi.Credentials{}, HTTP: a.opts.HTTP}
		var raw map[string]any
		_ = json.Unmarshal(ws.Settings, &raw)
		for _, f := range schemaFields(entry.Plugin.CredentialSchema()) {
			v, _, _ := a.Secrets.Get(credentialReference(entry.Plugin, raw, f.Name))
			env.Credentials[f.Name] = v
		}
		choices, _ = provider.CleanupSetup(ctx, ws, env)
		cancel()
	}
	a.fillBuiltin(&pg, *entry, choices)
	render := func(status int) {
		pickerGroups(&pg.Reactions)
		pg.ImageOrigins = imageOrigins(pg.Reactions.Options)
		if pg.ImageOrigins != "" {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' "+pg.ImageOrigins+"; script-src 'self'; style-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_ = workflowSettingsTemplate.ExecuteTemplate(w, "workflow-settings", pg)
	}
	if r.Method == "POST" {
		// Decisions about pending deletes change no configuration, so they
		// work with a managed configuration too.
		switch action := r.FormValue("action"); action {
		case "brake_delete", "brake_keep":
			decision := brakeDelete
			if action == "brake_keep" {
				decision = brakeKeep
			}
			n, e := a.decideBrake(r.Context(), ws.ID, decision)
			if e != nil {
				pg.Error = "Not done: " + e.Error()
				render(http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, "/settings/workflow?"+url.Values{"workspace": {ws.ID}, "decided": {decision}, "n": {strconv.Itoa(n)}}.Encode(), http.StatusSeeOther)
			return
		case "run_keep", "run_delete_now":
			k := pluginapi.Key{Channel: r.FormValue("channel"), RootTS: r.FormValue("root")}
			if e := a.pendingDeleteAction(r.Context(), ws.ID, k, strings.TrimPrefix(action, "run_")); e != nil {
				pg.Error = "Not done: " + e.Error()
				render(http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, "/settings/workflow?"+url.Values{"workspace": {ws.ID}, "run": {strings.TrimPrefix(action, "run_")}}.Encode(), http.StatusSeeOther)
			return
		}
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
			http.Redirect(w, r, "/settings/workflow?"+q.Encode(), http.StatusSeeOther)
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
		http.Redirect(w, r, "/settings/workflow?workspace="+url.QueryEscape(ws.ID)+"&saved=1", http.StatusSeeOther)
		return
	}
	if r.FormValue("saved") == "1" {
		pg.Notice = "Saved."
	}
	switch r.FormValue("decided") {
	case brakeDelete:
		pg.Notice = r.FormValue("n") + " threads will be deleted, each after every check passes again."
	case brakeKeep:
		pg.Notice = r.FormValue("n") + " threads are kept in " + pg.Platform + "."
	}
	switch r.FormValue("run") {
	case runKeep:
		pg.Notice = "Kept in " + pg.Platform + "."
	case runDeleteNow:
		pg.Notice = "Deleting now, after every check passes again."
	}
	if n := r.FormValue("moved"); n != "" {
		pg.Notice = "Archive moved: " + n + " threads copied and verified. The old folder " + r.FormValue("old") + " was kept; delete it after you check the archive."
	}
	if pg.Mode == pluginapi.WorkflowBuilder {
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
	mode := r.FormValue("mode")
	if mode == "" { // the earlier form had only "Run workflow steps"
		mode = pluginapi.WorkflowBuiltin
		if r.FormValue("enabled") == "true" {
			mode = pluginapi.WorkflowBuilder
		}
	}
	if mode != pluginapi.WorkflowBuiltin && mode != pluginapi.WorkflowBuilder {
		return nil, "Choose a workflow mode."
	}
	pg.Mode = mode
	raw["workflow_steps"] = mode == pluginapi.WorkflowBuilder
	delete(raw, "export_dir")
	if dir := strings.TrimSpace(r.FormValue("export_dir")); dir != "" {
		pg.ExportDir = dir
		if !filepath.IsAbs(dir) {
			return nil, "The export folder must be an absolute path, for example " + pg.DefaultExportDir
		}
		raw["export_dir"] = filepath.Clean(dir)
	}
	wf, _ := raw["workflow"].(map[string]any)
	if wf == nil {
		wf = map[string]any{}
	}
	wf["mode"] = mode
	raw["workflow"] = wf
	if r.FormValue("builtin_form") != "1" {
		return raw, ""
	}
	// Trigger.
	reactions := splitList(strings.Join(r.Form["trigger_reactions"], ","))
	pg.Reactions.Value = strings.Join(reactions, ",")
	owners := splitList(strings.Join(r.Form["trigger_owners"], ","))
	pg.Owners.Selected = map[string]bool{}
	for _, o := range owners {
		pg.Owners.Selected[o] = true
	}
	if pg.Owners.Type == "text" {
		pg.Owners.Value = strings.Join(owners, ",")
	}
	pg.Match, pg.Who, pg.Channels = r.FormValue("match"), r.FormValue("who"), strings.TrimSpace(r.FormValue("channels"))
	if len(reactions) == 0 {
		return nil, "Choose at least one trigger reaction."
	}
	if pg.Match != "any" && pg.Match != "all" || pg.Who != "any" && pg.Who != "owner" {
		return nil, "Choose who may trigger and how reactions match."
	}
	if pg.Who == "owner" && len(owners) == 0 {
		return nil, "Choose at least one owner, or let anyone trigger."
	}
	trigger := map[string]any{"reactions": reactions, "match": pg.Match, "who": pg.Who}
	if len(owners) > 0 {
		trigger["owners"] = owners
	}
	raw["trigger"] = trigger
	// The channel picker posts channel_mode and checked channels; a posted
	// text list (the earlier form, scripts) is still accepted.
	channels := splitList(strings.Join(r.Form["channels"], ","))
	switch mode := r.FormValue("channel_mode"); {
	case mode == "auto" || mode == "" && (len(channels) == 0 || pg.Channels == "auto"):
		raw["channels"] = "auto"
		pg.AutoChannels = true
	case len(channels) == 0:
		return nil, "Choose at least one channel, or All channels the app is in."
	default:
		raw["channels"] = channels
		pg.AutoChannels = false
	}
	for i := range pg.ChannelChoices {
		pg.ChannelChoices[i].Selected = slices.Contains(channels, pg.ChannelChoices[i].ID)
	}
	// Steps.
	pg.SaveEnabled, pg.SaveFormat, pg.SaveFolder = r.FormValue("save_enabled") == "true", r.FormValue("save_format"), strings.TrimSpace(r.FormValue("save_folder"))
	pg.NotifyEnabled, pg.NotifyReaction, pg.NotifyReply = r.FormValue("notify_enabled") == "true", strings.Trim(strings.TrimSpace(r.FormValue("notify_reaction")), ":"), r.FormValue("notify_reply") == "true"
	pg.DeleteEnabled, pg.Undo = r.FormValue("delete_enabled") == "true", strings.TrimSpace(r.FormValue("undo_minutes"))
	format, ok := config.WorkflowFormats[pg.SaveFormat]
	if !ok {
		return nil, "Choose a file format: markdown, json or text."
	}
	if !config.ValidFolderTemplate(pg.SaveFolder) {
		return nil, "The subfolder must be a relative path of up to 4 folders without “..”, for example {channel}/{yyyy}-{mm}."
	}
	undo, e := strconv.ParseFloat(pg.Undo, 64)
	if e != nil || undo < 0 || undo > config.MaxUndoMinutes {
		return nil, "The undo window must be between 0 and 1440 minutes."
	}
	if pg.NotifyEnabled && pg.NotifyReaction == "" && !pg.NotifyReply {
		return nil, "Notify needs a reaction, a reply, or both."
	}
	if pg.NotifyReaction != "" && (slices.Contains(reactions, pg.NotifyReaction) || slices.Contains(ws.CleanupApproval().Reactions, pg.NotifyReaction)) {
		return nil, "The notify reaction must differ from the trigger and delete-approval reactions; otherwise ChatKeeper's own reaction would keep the thread triggered."
	}
	if pg.NotifyEnabled && pg.NotifyReply && pg.DeleteEnabled {
		return nil, "Reply in thread cannot be combined with Delete: the reply would be archived and deleted too. Use a notify reaction instead."
	}
	if pg.DeleteEnabled && !ws.Cleanup.Enabled {
		return nil, "Turn on cleanup in Settings > Cleanup (owners, delete-approval reaction and deletion token) before turning on Delete."
	}
	wf["save_file"] = map[string]any{"enabled": pg.SaveEnabled, "format": format, "folder": pg.SaveFolder}
	wf["notify"] = map[string]any{"enabled": pg.NotifyEnabled, "reaction": pg.NotifyReaction, "reply": pg.NotifyReply}
	// Keep delete settings the form does not show (marker, in_thread).
	del, _ := wf["delete"].(map[string]any)
	if del == nil {
		del = map[string]any{}
	}
	del["enabled"], del["undo_minutes"] = pg.DeleteEnabled, undo
	wf["delete"] = del
	return raw, ""
}
