package web

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"

	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var reactionName = regexp.MustCompile(`^[a-z0-9_+'-]{1,100}$`)

// Fields the editor posts beside the ones in workflow_form.go: the two
// status emoji (short names) and the thread file's format.
const (
	fieldNotifyReaction = "notify_reaction"
	fieldMarkerReaction = "marker_reaction"
	fieldSaveFormat     = "save_format"
)

// What the editor says, and applyRule answers, when a step that needs the
// saved copy is asked for while Save is off.
const (
	needsSaveFile   = "A thread file needs Save on: it is made from the saved copy."
	needsSaveMark   = "Marks need Save on: they show that a thread was saved."
	needsSaveDelete = "Delete needs Save on, so nothing is deleted without a saved copy."
)

// ruleSetup is what applyRule is given for a workspace that setup has just
// written and that is not running yet: who the pasted token belongs to and
// the people setup offered.
type ruleSetup struct {
	access pluginapi.DeleteAccess
	people []pluginapi.Choice
	// facts is setup's directory: it knows the app's own ids (R24).
	facts pluginapi.WorkspaceFacts
}

// applyRule saves one change of the workflow editor, from the Workflow page
// or from setup screen 2. It returns a short notice on success, what to
// fix, or the sentence a person confirms before the people they chose can
// delete.
//
// Who may delete changes only through the who control (who_changed), and
// adding someone needs owners_consent; every other save keeps the delete
// owners exactly as they are.
func (a *App) applyRule(ctx context.Context, id string, f url.Values) (string, string, string) {
	return a.applyRuleFor(ctx, id, f, nil)
}

// applyRuleFor is applyRule; setup passes what it already knows about a
// workspace that is not running yet.
func (a *App) applyRuleFor(ctx context.Context, id string, f url.Values, setup *ruleSetup) (string, string, string) {
	if !config.Writable(a.opts.Config) {
		return "", "This configuration is managed. Change it in the configuration file.", ""
	}
	a.rulesMu.Lock()
	defer a.rulesMu.Unlock()
	cfg, e := config.Load(a.opts.Config, false)
	if e != nil {
		return "", "The configuration could not be read, so nothing was changed.", ""
	}
	var entry *config.Entry
	for i := range cfg.Workspaces {
		if cfg.Workspaces[i].Workspace.ID == id {
			entry = &cfg.Workspaces[i]
		}
	}
	if entry == nil {
		return "", "This workspace no longer exists.", ""
	}
	entry.Credentials = maps.Clone(entry.Credentials)
	ws := entry.Workspace
	manifest := entry.Plugin.Manifest()
	running := a.running(id)
	var access pluginapi.DeleteAccess
	if setup != nil {
		access = setup.access
	} else if running != nil {
		// The token owner is what "You" means, so wait for the first probe.
		p := a.probe(running)
		for i := 0; !p.done && i < 250 && ctx.Err() == nil; i++ {
			time.Sleep(20 * time.Millisecond)
			p = a.probe(running)
		}
		access = p.access
	}
	raw := map[string]any{}
	if json.Unmarshal(ws.Settings, &raw) != nil {
		return "", "The configuration could not be read, so nothing was changed.", ""
	}
	before, _ := json.Marshal(raw)
	tr := mapIn(raw, "trigger")
	wf := mapIn(raw, "workflow")
	del := mapIn(wf, "delete")
	recommended := f.Get("recommended") == "1" && f.Get("consent") == "1"
	dir := a.cachedDirectory(ctx, *entry, -1)
	if setup != nil {
		dir.people = setup.people
	}

	// Emoji.
	reactions := ws.Trigger.Reactions
	if emoji := strings.Trim(f.Get("reaction"), ":"); emoji != "" && (len(reactions) == 0 || emoji != reactions[0] || recommended) {
		if !reactionName.MatchString(emoji) {
			return "", "Choose an emoji from the list.", ""
		}
		// A status emoji changed in the same save is judged below.
		if emoji == firstNonEmpty(strings.Trim(f.Get(fieldNotifyReaction), ":"), ws.Workflow.Notify.Reaction) || emoji == firstNonEmpty(strings.Trim(f.Get(fieldMarkerReaction), ":"), ws.Workflow.Delete.Marker) {
			return "", "ChatKeeper adds that emoji itself. Choose another one.", ""
		}
		reactions = []string{emoji}
		tr["reactions"], tr["match"] = reactions, "any"
	} else if recommended && len(reactions) > 1 {
		reactions = reactions[:1]
		tr["reactions"], tr["match"] = reactions, "any"
	}

	// Who. Only the who control changes who may save, and with it who may
	// delete; anyone it adds to the deleters needs the confirmation.
	installer := installerOf(access)
	owners := slices.Clone(ws.Trigger.Owners)
	if f.Get("who_changed") == "1" {
		known := map[string]bool{}
		for _, p := range dir.people {
			known[p.ID] = true
		}
		// Everyone the pickers list, people and apps alike.
		var facts pluginapi.WorkspaceFacts
		if setup != nil {
			facts = setup.facts
		} else if running != nil {
			facts = a.directory(ctx, id)
			for _, p := range facts.People {
				known[p.ID] = true
			}
		}
		for _, o := range ws.Trigger.Owners {
			known[o] = true
		}
		for _, o := range deleters(ws) {
			known[o] = true
		}
		picked := []string{}
		for _, o := range f["owners"] {
			if o != installer && known[o] && !slices.Contains(picked, o) {
				picked = append(picked, o)
			}
		}
		who := f.Get("who")
		if who == "people" && len(picked) == 0 && installer != "" {
			who = "owner"
		}
		if who != "owner" && who != "people" && who != "any" {
			return "", "Choose who can save threads.", ""
		}
		// R24: the app itself is never an actor, whatever the form sent. It
		// is known by the ids its own token answered with, never by name.
		// Under "You" the ticks choose nobody, so they are not judged.
		if who != "owner" {
			if e := RefuseOwnBot(facts, f["owners"]); e != nil {
				return "", e.Error(), ""
			}
		}
		owners = []string{}
		if installer != "" {
			owners = append(owners, installer)
		}
		if who != "owner" {
			owners = append(owners, picked...)
		}
		if e := RefuseOwnBot(facts, owners); e != nil {
			return "", e.Error(), ""
		}
		if who != "any" && len(owners) == 0 {
			return "", "ChatKeeper can't tell who you are yet. Choose the person under \"You and these people\", or paste your token first.", ""
		}
		// Everyone newly able to delete, "You" included, needs the confirmation.
		current := ws.CleanupApproval().Owners
		added := []string{}
		for _, o := range owners {
			if !slices.Contains(current, o) {
				added = append(added, personName(dir.people, o))
			}
		}
		if len(added) > 0 && f.Get("owners_consent") != "1" {
			return "", "", andList(added) + " will be able to delete threads by reacting."
		}
		tr["who"] = map[bool]string{true: "any", false: "owner"}[who == "any"]
		if len(owners) > 0 {
			tr["owners"] = owners
			ap := mapIn(mapIn(raw, "cleanup"), "approval")
			ap["who"], ap["owners"] = "owner", owners
			if _, has := ap["reactions"]; !has && len(reactions) > 0 {
				ap["reactions"] = reactions
			}
			if _, has := ap["match"]; !has {
				ap["match"] = "any"
			}
		} else {
			delete(tr, "owners")
		}
	}

	// Channels.
	channelsChanged := false
	switch f.Get("channel_mode") {
	case "auto":
		if !ws.AutoChannels {
			raw["channels"], channelsChanged = "auto", true
		}
	case "pick":
		allowed := map[string]bool{}
		for _, c := range dir.channels {
			allowed[c.ID] = true
		}
		for _, c := range ws.Channels {
			allowed[c] = true
		}
		list := []string{}
		for _, c := range f["channels"] {
			if allowed[c] && !slices.Contains(list, c) {
				list = append(list, c)
			}
		}
		if len(list) == 0 {
			return "", "Choose at least one channel.", ""
		}
		if ws.AutoChannels || !slices.Equal(list, ws.Channels) {
			if hook, ok := entry.Plugin.(pluginapi.SimpleSetup); ok {
				input, _ := json.Marshal(map[string]any{"channels": list, "reactions": reactions[:min(len(reactions), 1)], "match": "any"})
				env := pluginapi.Env{Credentials: a.savedCredentials(*entry), HTTP: a.opts.HTTP}
				res, e := core.Call(ctx, 15*time.Second, func(c context.Context) (pluginapi.StepResult, error) {
					return hook.SetupRule(c, setupState(ws), input, env)
				})
				if e != nil || !res.OK {
					msg := "Could not use those channels. Try again."
					if len(res.Messages) > 0 {
						msg = res.Messages[0]
					}
					return "", msg, ""
				}
			}
			raw["channels"], channelsChanged = list, true
		}
	}

	// Minutes.
	if m := f.Get("minutes"); m != "" {
		n, e := strconv.Atoi(m)
		if e != nil || !slices.Contains(ruleMinutes, n) {
			return "", "Choose one of the listed times.", ""
		}
		if minutesOf(ws.Workflow.Delete.Undo) != m {
			del["undo_minutes"] = n
		}
	}

	// The status emoji (#94). Each must differ from the emoji that starts
	// the workflow and from the other one.
	notifyEmoji := ws.Workflow.Notify.Reaction
	if nt, ok := wf["notify"].(map[string]any); ok {
		notifyEmoji, _ = nt["reaction"].(string)
	}
	wasNotify := notifyEmoji
	markerEmoji := ws.Workflow.Delete.Marker
	for _, c := range []struct {
		field string
		value *string
	}{{fieldNotifyReaction, &notifyEmoji}, {fieldMarkerReaction, &markerEmoji}} {
		name := strings.Trim(f.Get(c.field), ":")
		if name == "" || name == *c.value {
			continue
		}
		if !reactionName.MatchString(name) {
			return "", "Choose an emoji from the list.", ""
		}
		*c.value = name
	}
	if notifyEmoji != wasNotify || markerEmoji != ws.Workflow.Delete.Marker {
		if slices.Contains(reactions, notifyEmoji) || slices.Contains(reactions, markerEmoji) {
			return "", "Choose a different emoji; this one starts the workflow.", ""
		}
		if notifyEmoji != "" && notifyEmoji == markerEmoji {
			return "", "Choose a different emoji; ChatKeeper already uses this one for the other mark.", ""
		}
		if notifyEmoji != wasNotify {
			mapIn(wf, "notify")["reaction"] = notifyEmoji
		}
		if _, on := del["marker"]; on && markerEmoji != "" {
			del["marker"] = markerEmoji
		}
	}

	// Save, the step every other step works from. Thread file, marks and
	// Delete need the saved copy, so turning Save off turns them off with
	// it (the notice names them), and none can be turned on while it is off.
	saveOff := ws.Workflow.SaveOff
	turnedOff := []string{}
	if posted := f[fieldSave]; len(posted) > 0 {
		on := slices.Contains(posted, "on")
		if on {
			delete(wf, "save")
		} else {
			wf["save"] = map[string]any{"enabled": false}
		}
		if !on && !saveOff {
			if ws.Workflow.SaveFile.Enabled {
				turnedOff = append(turnedOff, "thread file")
			}
			if ws.Workflow.Notify.Enabled || ws.Workflow.Delete.Marker != "" {
				turnedOff = append(turnedOff, "marks")
			}
			if deletesAny(ws) || ws.Workflow.Delete.Enabled {
				turnedOff = append(turnedOff, "Delete")
			}
			mapIn(wf, "save_file")["enabled"] = false
			mapIn(wf, "notify")["enabled"] = false
			// Both marks: the waiting mark too, so Save on again leaves
			// Mark off like the other steps.
			delete(del, "marker")
			// Nothing may delete while nothing is saved, by any path.
			mapIn(wf, "delete")["enabled"] = false
			if cl, ok := raw["cleanup"].(map[string]any); ok {
				cl["enabled"] = false
			}
		}
		saveOff = !on
	}
	savedOff := saveOff && !ws.Workflow.SaveOff // off in this very save
	wantDelete := f.Get(fieldDelete)
	if posted := f[fieldDelete]; len(posted) > 0 { // hidden "off" then the switch's "on"
		wantDelete = "off"
		if slices.Contains(posted, "on") {
			wantDelete = "on"
		}
	}
	if savedOff {
		wantDelete = "off"
	}
	if saveOff && !savedOff {
		switch {
		case wantDelete == "on":
			return "", needsSaveDelete, ""
		case f.Get("options") == "1" && f.Get(fieldSaveFile) == "on":
			return "", needsSaveFile, ""
		case f.Get("options") == "1" && f.Get(fieldNotify) == "on":
			return "", needsSaveMark, ""
		}
	}

	// The step switches and what they hold. While Save is off they stay as
	// they are: off.
	if f.Get("options") == "1" && !saveOff {
		sf := mapIn(wf, "save_file")
		sf["enabled"] = f.Get("save_file") == "on"
		if format := f.Get(fieldSaveFormat); format != "" {
			canonical, ok := config.WorkflowFormats[format]
			if !ok {
				return "", "Choose one of the listed file formats.", ""
			}
			if canonical != ws.Workflow.SaveFile.Format {
				sf["format"] = canonical
			}
		}
		if _, has := sf["format"]; !has {
			sf["format"] = pluginapi.FormatMarkdown
		}
		folder := strings.TrimSpace(f.Get("save_folder"))
		if !config.ValidFolderTemplate(folder) {
			return "", "The subfolder must be a relative path of up to 4 folders, for example {channel}/{yyyy}-{mm}.", ""
		}
		if folder == "" {
			delete(sf, "folder")
		} else {
			sf["folder"] = folder
		}
		nt := mapIn(wf, "notify")
		if notifyEmoji == "" && manifest.Defaults.Notify != "" && !slices.Contains(reactions, manifest.Defaults.Notify) && manifest.Defaults.Notify != markerEmoji {
			notifyEmoji = manifest.Defaults.Notify
			nt["reaction"] = notifyEmoji
		}
		// The Mark switch, when posted off, turns both marks off whatever the
		// boxes say; on leaves the boxes' choices as they are.
		markOff := len(f["mark"]) > 0 && !slices.Contains(f["mark"], "on")
		nt["enabled"] = !markOff && f.Get("notify") == "on" && (notifyEmoji != "" || nt["reply"] == true)
		if !markOff && f.Get("marker") == "on" {
			marker := firstNonEmpty(markerEmoji, manifest.Defaults.Marker)
			if marker != "" && !slices.Contains(reactions, marker) && marker != notifyEmoji {
				del["marker"] = marker
			}
		} else if !ws.Workflow.SaveOff {
			// Save was off, so the box could not be ticked: the waiting
			// mark stays as it was.
			delete(del, "marker")
		}
	}

	// Delete. Off stops every path that deletes: the built-in step, an
	// older batch schedule and the platform's automation steps all need
	// cleanup on. Pending deletes are then kept (builtinReconcile).
	turnOn := wantDelete == "on" && !deletesAny(ws)
	// A workspace whose steps run from the platform's automation tool
	// stays that way: Delete on lets its delete step delete, each time
	// after the person confirms there. Nothing switches to the rule.
	builder := builderSteps(ws)
	switch {
	case wantDelete == "off" && (deletesAny(ws) || ws.Workflow.Delete.Enabled):
		del["enabled"] = false
		if cl, ok := raw["cleanup"].(map[string]any); ok {
			cl["enabled"] = false
		}
	case turnOn && f.Get("consent") != "1":
		return "", "Confirm that marked threads will be deleted before turning delete on.", ""
	case turnOn:
		if running != nil && (access.Level == "" || access.Level == "none") {
			da, ok := entry.Plugin.(pluginapi.DeleteAccessor)
			creds := a.savedCredentials(*entry)
			if ok && creds["cleanup_token"] != "" {
				access, _ = core.Call(ctx, 10*time.Second, func(c context.Context) (pluginapi.DeleteAccess, error) {
					return da.DeleteAccess(c, ws, pluginapi.Env{Credentials: creds, HTTP: a.opts.HTTP}, creds["cleanup_token"]), nil
				})
			}
		}
		if access.Level != "own" && access.Level != "all" {
			return "", "ChatKeeper can save threads but can't delete them yet. Paste your token first.", ""
		}
		if installer == "" {
			installer = access.Who.UserID
			owners = append([]string{installer}, owners...)
			tr["owners"] = owners
		}
		if !builder {
			// Leaving steps-instead-of-the-rule turns those steps off; the
			// steps beside the rule stay as they are.
			if !ws.Builtin() {
				raw["workflow_steps"] = false
			}
			wf["mode"] = pluginapi.WorkflowBuiltin
			del["enabled"] = true
			if _, has := del["undo_minutes"]; !has {
				del["undo_minutes"] = 1
			}
			if _, has := del["in_thread"]; !has {
				del["in_thread"] = true
			}
		}
		cl := mapIn(raw, "cleanup")
		if cl["enabled"] != true {
			cl["enabled"], cl["scope"], cl["min_age_hours"], cl["allow_zero_age"] = true, "thread", 0, true
			cl["allow_others"] = access.Level == "all"
			// As the setup wizard writes it: ChatKeeper's own posts are
			// deleted with the thread.
			cl["delete_own_posts"] = true
			delete(cl, "every_hours")
			delete(cl, "schedule_since")
		}
		if cl["token_env"] == nil {
			cl["token_env"] = raw["cleanup_token_env"]
		}
	}

	if recommended {
		if !ws.Builtin() {
			raw["workflow_steps"] = false
		}
		wf["mode"] = pluginapi.WorkflowBuiltin
		// Older deletes become the built-in step, as the consent says.
		if deletesAny(ws) && !deleteOn(ws) {
			del["enabled"] = true
			if _, has := del["undo_minutes"]; !has {
				del["undo_minutes"] = 1
			}
			if _, has := del["in_thread"]; !has {
				del["in_thread"] = true
			}
		}
		if cl, ok := raw["cleanup"].(map[string]any); ok {
			cl["scope"], cl["min_age_hours"], cl["allow_zero_age"] = "thread", 0, true
			delete(cl, "every_hours")
			delete(cl, "schedule_since")
		}
	}

	// One reaction does both. The delete owners stay as they are: Delete
	// turned on for the first time deletes for the installer only.
	if cl, ok := raw["cleanup"].(map[string]any); ok && (cl["enabled"] == true || turnOn) {
		if _, has := cl["approval"]; !has && turnOn && installer != "" {
			cl["approval"] = map[string]any{"who": "owner", "owners": []string{installer}}
		}
		if ap, ok := cl["approval"].(map[string]any); ok {
			old := ws.CleanupApproval().Reactions
			if len(old) == 0 || slices.Equal(old, ws.Trigger.Reactions) || recommended {
				ap["reactions"] = reactions
			}
			if _, has := ap["match"]; !has {
				ap["match"] = "any"
			}
		}
	}

	after, _ := json.Marshal(raw)
	if string(after) == string(before) {
		return "", "", ""
	}
	if e := config.UpdateValidated(a.opts.Config, ws.ID, raw, func(path string) error { _, err := config.Load(path, false); return err }); e != nil {
		return "", "That change was not saved: the settings did not pass the check. Try another choice.", ""
	}
	if e := a.Manager.Reload(); e != nil {
		return "", "Saved, but ChatKeeper could not restart this workspace. Open Activity for details.", ""
	}
	a.reconcileBuiltin()
	a.forgetProbe(ws.ID)
	if channelsChanged {
		a.forgetDirectory(ws.ID)
	}
	if turnOn && builder {
		// A new start: no delete epoch of an earlier rule stays armed, so
		// nothing marked before now is ever deleted on its account.
		a.dropEpoch(ws.ID)
		return "Delete is on. The delete step in your " + manifest.Name + " workflows now deletes a thread after you confirm it there.", "", ""
	}
	if turnOn {
		return "Delete is on. Threads marked from now on are saved, then deleted.", "", ""
	}
	switch {
	case savedOff && len(turnedOff) > 0:
		list := andList(turnedOff)
		return "Save is off, so this workflow does nothing now. " + strings.ToUpper(list[:1]) + list[1:] + " turned off with it: " + map[bool]string{true: "it needs", false: "they need"}[len(turnedOff) == 1] + " the saved copy.", "", ""
	case savedOff:
		return "Save is off, so this workflow does nothing now.", "", ""
	case !saveOff && ws.Workflow.SaveOff:
		return "Save is on. The other steps stay off until you turn them on.", "", ""
	}
	return "Saved.", "", ""
}

// ruleAction handles the per-thread, brake, waiting-queue and join buttons.
func (a *App) ruleAction(w http.ResponseWriter, r *http.Request, running *app.Running) {
	ws := running.Entry.Workspace
	ctx := context.WithoutCancel(r.Context())
	var err error
	switch r.URL.Path {
	case "/workflow/run":
		action := r.FormValue("action")
		if action != runKeep && action != runDeleteNow && action != runRetry {
			http.Error(w, "Choose a listed action.", http.StatusBadRequest)
			return
		}
		err = a.pendingDeleteAction(ctx, ws.ID, pluginapi.Key{Channel: r.FormValue("channel"), RootTS: r.FormValue("root")}, action)
	case "/workflow/brake":
		decision := r.FormValue("action")
		if decision != brakeDelete && decision != brakeKeep {
			http.Error(w, "Choose a listed action.", http.StatusBadRequest)
			return
		}
		_, err = a.decideBrake(ctx, ws.ID, decision)
	case "/workflow/waiting":
		decision := r.FormValue("action")
		if decision != waitingKeep && decision != waitingDelete {
			http.Error(w, "Choose a listed action.", http.StatusBadRequest)
			return
		}
		_, err = a.decideWaiting(ctx, ws.ID, decision)
	case "/workflow/join":
		channel := r.FormValue("channel")
		if ws.AutoChannels || !slices.Contains(ws.Channels, channel) {
			http.Error(w, "Choose one of this workspace's channels.", http.StatusBadRequest)
			return
		}
		hook, ok := running.Entry.Plugin.(pluginapi.SimpleSetup)
		if !ok {
			http.Error(w, "This platform cannot join channels.", http.StatusConflict)
			return
		}
		input, _ := json.Marshal(map[string]any{"channels": ws.Channels, "reactions": ws.Trigger.Reactions[:min(len(ws.Trigger.Reactions), 1)], "match": "any"})
		env := pluginapi.Env{Credentials: a.savedCredentials(running.Entry), HTTP: a.opts.HTTP}
		res, e := core.Call(ctx, 15*time.Second, func(c context.Context) (pluginapi.StepResult, error) {
			return hook.SetupRule(c, setupState(ws), input, env)
		})
		if e == nil && !res.OK {
			e = errors.New("join refused")
		}
		err = e
		a.forgetProbe(ws.ID)
		a.forgetDirectory(ws.ID)
	}
	if err != nil {
		http.Error(w, "That did not work. Go back, refresh and try again.", http.StatusConflict)
		return
	}
	http.Redirect(w, r, back(r, ws.ID), http.StatusSeeOther)
}
