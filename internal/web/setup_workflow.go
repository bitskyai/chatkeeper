package web

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// simpleRuleView is setup screen 2: the workflow editor, for a workspace
// that is not saved yet.
type simpleRuleView struct{ *rulesView }

// setupSentence is the workflow setup is about to save, as words.
func setupSentence(v *rulesView) sentenceView {
	s := sentenceView{Who: "you", Verb: "react", Emoji: emojiGlyph(v.Emoji, nil), Channels: "all channels ChatKeeper is in", Folder: v.Setup.Folder, Delay: delayLabel(v.Minutes), Platform: v.Platform, Delete: v.Delete}
	for _, c := range v.Reactions {
		if c.ID == v.Emoji && c.Glyph != "" {
			s.Emoji = c.Glyph
		}
	}
	if v.Installer != "" && v.Installer != "you" {
		s.Who = "you (" + v.Installer + ")"
	}
	others := []string{}
	for _, c := range v.People {
		if c.Selected {
			others = append(others, c.Label)
		}
	}
	switch {
	case v.WhoMode == whoAny:
		s.Who, s.Verb, s.Anyone = "anyone", "reacts", true
	case len(others) > 0:
		s.Who = "you and " + strings.Join(others, ", ")
	}
	if v.ChannelMode == channelsPick {
		s.Channels = "the channels you pick"
	}
	if v.Notify {
		s.Marks = v.NotifyEmoji
	}
	return s
}

func (a *App) simpleRule(w http.ResponseWriter, r *http.Request, id, csrf string, z *wizard, p pluginapi.Plugin) {
	hook := p.(pluginapi.SimpleSetup)
	env := pluginapi.Env{Credentials: maps.Clone(z.Credentials), HTTP: a.opts.HTTP}
	state := pluginapi.SetupState{}
	for k, v := range z.Data {
		state[k] = append(json.RawMessage(nil), v...)
	}
	// A request owns the wizard lock; hooks are bounded and get copied state below.
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	access := pluginapi.DeleteAccess{Level: "none"}
	if da, ok := p.(pluginapi.DeleteAccessor); ok && z.Credentials["cleanup_token"] != "" {
		settings, _ := json.Marshal(z.Data)
		access, _ = core.Call(ctx, 3*time.Second, func(c context.Context) (pluginapi.DeleteAccess, error) {
			return da.DeleteAccess(c, pluginapi.Workspace{Settings: settings}, env, z.Credentials["cleanup_token"]), nil
		})
	}
	var team string
	_ = json.Unmarshal(z.Data["team_name"], &team)
	name := workspaceSlug(team)
	base := name
	for n := 2; ; n++ {
		exists := false
		for _, running := range a.Manager.List() {
			if running.Entry.Workspace.ID == name {
				exists = true
			}
		}
		if !exists {
			break
		}
		name = fmt.Sprintf("%s-%d", base[:min(len(base), 60)], n)
	}
	manifest := p.Manifest()
	v := &rulesView{Mode: editorSetup, Workspace: setupWorkspace, CSRF: csrf, Platform: manifest.Name, Installer: access.Name, WhoMode: whoOwner, ChannelMode: channelsAuto, Minutes: "1", Save: true, SaveFile: true, Notify: true, Marker: true,
		Setup: &setupEditor{Name: name, Folder: filepath.Join(StorageRoot(a.opts.Home, a.opts.Mode), name), Level: access.Level}}
	v.CanDelete = access.Level == "own" || access.Level == "all"
	v.Delete = v.CanDelete
	if access.Who.UserID == "" {
		v.WhoMode = whoAny
	}
	trigger, notifyEmoji, markerEmoji, format := manifest.Defaults.Trigger, "", "", ""
	picked := map[string]bool{}
	selected := map[string]bool{}
	if r.Method == "POST" && r.URL.Path != "/setup/channels" {
		// What the person chose, kept when the screen is shown again.
		_ = r.ParseForm()
		trigger = firstNonEmpty(strings.Trim(r.FormValue(fieldReaction), ":"), strings.Trim(r.FormValue("reactions"), ":"), trigger)
		notifyEmoji, markerEmoji, format = strings.Trim(r.FormValue(fieldNotifyReaction), ":"), strings.Trim(r.FormValue(fieldMarkerReaction), ":"), r.FormValue(fieldSaveFormat)
		v.Setup.Name, v.Setup.Folder = firstNonEmpty(r.FormValue("workspace"), v.Setup.Name), firstNonEmpty(r.FormValue("storage"), v.Setup.Folder)
		v.Minutes = firstNonEmpty(r.FormValue(fieldMinutes), v.Minutes)
		for _, o := range r.Form[fieldOwners] {
			picked[o] = true
		}
		// The mode chosen wins: boxes left ticked under "You" choose nobody.
		switch who := r.FormValue(fieldWho); {
		case who == whoAny || access.Who.UserID == "":
			v.WhoMode = whoAny
		case who == whoPeople && len(picked) > 0:
			v.WhoMode = whoPeople
		default:
			v.WhoMode = whoOwner
			clear(picked)
		}
		if r.FormValue(fieldChannelMode) == channelsPick {
			v.ChannelMode = channelsPick
			for _, ch := range r.Form[fieldChannels] {
				selected[ch] = true
			}
		}
		v.SaveFile, v.Notify, v.Marker = r.FormValue(fieldSaveFile) == "on", r.FormValue(fieldNotify) == "on", r.FormValue(fieldMarker) == "on"
	}
	choices, err := core.Call(ctx, 15*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return hook.SetupRule(c, state, nil, env) })
	for _, c := range choices.Choices {
		if c.ID != "auto" {
			v.Channels = append(v.Channels, ruleChoice{ID: c.ID, Label: c.Label, Selected: selected[c.ID]})
		}
	}
	if r.URL.Path == "/setup/channels" {
		a.render(w, page{Simple: true, Title: "Your rule", Kind: "simple-rule", CSRF: csrf, Rule: &simpleRuleView{v}})
		return
	}
	// Reuse the plugin's reaction picker without introducing platform vocabulary.
	var reactions []pluginapi.Choice
	for _, step := range p.SetupFlow() {
		if step.ID == "trigger" && step.Prepare != nil {
			res, e := core.Call(ctx, 10*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return step.Prepare(c, state, env) })
			if e == nil {
				reactions = res.Choices
			}
			break
		}
	}
	v.fillEmoji(trigger, notifyEmoji, markerEmoji, manifest.Defaults, reactions)
	v.fillFormats(config.WorkflowFormats[format])
	people, _ := core.Call(ctx, 10*time.Second, func(c context.Context) ([]pluginapi.Choice, error) { return hook.SetupPeople(c, state, env) })
	for _, person := range people {
		if person.ID == access.Who.UserID {
			continue
		}
		v.People = append(v.People, ruleChoice{ID: person.ID, Label: personLabel(person.Label, person.ID), Selected: picked[person.ID]})
		if picked[person.ID] {
			v.Owners = append(v.Owners, person.ID)
		}
	}
	if v.Installer == "" {
		v.Installer = "you"
	}
	v.Sentence = setupSentence(v)
	pg := page{Simple: true, Title: "Your rule", Kind: "simple-rule", Body: "This is what ChatKeeper will do. Change anything, or just continue.", CSRF: csrf, Step: 2, Steps: 3, Rule: &simpleRuleView{v}, Platform: manifest.Name}
	if src, ok := a.setupSource(z); ok {
		// The picker lists the workspace's own emoji, as images.
		pg.ImageOrigins = emojiOrigins(v.Pickers, a.factsFrom(ctx, src))
	}
	if err != nil {
		pg.Error = "Could not read your channels. Try again."
	}
	if r.Method == "POST" {
		a.installMu.Lock()
		defer a.installMu.Unlock()
		channels := r.Form[fieldChannels]
		if v.ChannelMode != channelsPick {
			channels = []string{"auto"}
		}
		minutes, e := strconv.Atoi(v.Minutes)
		after := r.FormValue("after_archive")
		if access.Level == "none" {
			after = AfterArchiveKeep
		}
		switch {
		case after != AfterArchiveDelete && after != AfterArchiveKeep:
			pg.Error = "Choose Keep this on and continue, or Save only."
		case !workspacePattern.MatchString(v.Setup.Name):
			pg.Error = "Use lowercase letters, numbers, underscores or hyphens for the workspace name."
		case e != nil || !slices.Contains(ruleMinutes, minutes):
			pg.Error = "Choose a listed number of minutes."
		case a.opts.Mode == "server" && !confined(StorageRoot(a.opts.Home, a.opts.Mode), v.Setup.Folder):
			pg.Error = "Choose a folder inside the server data root."
		case !config.Writable(a.opts.Config):
			pg.Error = "Could not save this workspace. Check the connection and folder, then try again."
		default:
			for _, running := range a.Manager.List() {
				if running.Entry.Workspace.ID == v.Setup.Name {
					pg.Error = "This workspace name is already in use. Choose another name."
				}
			}
			if pg.Error == "" {
				// The app's own ids, for R24. The request holds the wizard
				// lock, as setupSource asks.
				var self pluginapi.WorkspaceFacts
				if src, ok := a.setupSource(z); ok {
					self = a.factsFrom(ctx, src)
				}
				pg.Error, pg.Messages = a.saveSetup(ctx, p, hook, z, state, env, v, &ruleSetup{access: access, people: people, facts: self}, channels, after, r.Form)
			}
			if pg.Error == "" {
				z.Workspace = v.Setup.Name
				z.Step = 2
				z.TestStarted = time.Now()
				a.persist(id, z)
				http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
				return
			}
		}
		v.Delete = v.CanDelete && after != AfterArchiveKeep
		v.Sentence = setupSentence(v)
	}
	a.redactPage(&pg, z.Credentials)
	a.render(w, pg)
}

// saveSetup writes the new workspace: first as every install starts
// (applyInstallDefaults), then with what the person chose in the editor,
// through applyRule, the one place that reads the editor's form. A choice
// applyRule refuses leaves nothing behind: the workspace is taken out again
// and the screen says what to fix.
func (a *App) saveSetup(ctx context.Context, p pluginapi.Plugin, hook pluginapi.SimpleSetup, z *wizard, state pluginapi.SetupState, env pluginapi.Env, v *rulesView, known *ruleSetup, channels []string, after string, posted url.Values) (problem string, messages []string) {
	const failed = "Could not save this workspace. Check the connection and folder, then try again."
	input, _ := json.Marshal(map[string]any{"channels": channels, "reactions": []string{v.Emoji}, "match": "any"})
	result, e := core.Call(ctx, 15*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return hook.SetupRule(c, state, input, env) })
	if e != nil || !result.OK {
		return "Could not save your choices. Check the channels and emoji, then try again.", result.Messages
	}
	if z.merge(result.Data) != nil {
		return "Could not save your choices.", nil
	}
	name := v.Setup.Name
	draft := Draft{ID: name, Storage: v.Setup.Folder, Data: z.Data, Credentials: z.Credentials, References: z.References}
	entry, e := BuildEntry(ctx, p, draft)
	if e == nil {
		e = applyInstallDefaults(ctx, p, entry, z.Credentials, a.opts.HTTP, after)
	}
	if e == nil {
		e = SaveEntry(a.opts.Config, a.Secrets, p, draft, entry)
	}
	if e != nil {
		return failed, nil
	}
	// The editor's choices, in the editor's own field names.
	form := url.Values{fieldOptions: {"1"}, fieldMinutes: {v.Minutes}}
	for _, field := range []string{fieldSaveFile, fieldNotify, fieldMarker, fieldNotifyReaction, fieldMarkerReaction, fieldSaveFormat} {
		if value := posted.Get(field); value != "" {
			form.Set(field, value)
		}
	}
	chosen := []string{}
	for _, c := range v.People {
		if c.Selected {
			chosen = append(chosen, c.ID)
		}
	}
	if len(chosen) > 0 || v.WhoMode == whoAny && known.access.Who.UserID != "" {
		// The screen names everyone who will be able to delete; continuing
		// is the person's agreement.
		form.Set(fieldWho, v.WhoMode)
		form.Set(fieldWhoChanged, "1")
		form.Set(fieldOwnersConsent, "1")
		form[fieldOwners] = chosen
	}
	notice, problem, confirm := a.applyRuleFor(ctx, name, form, known)
	if problem == "" && confirm == "" && notice == "" {
		// Nothing differed from a new install: start it as it is.
		if a.Manager.Reload() != nil {
			problem = failed
		} else {
			a.reconcileBuiltin()
		}
	}
	if problem != "" || confirm != "" {
		_ = config.Update(a.opts.Config, name, nil)
		_ = a.Manager.Reload()
		return firstNonEmpty(problem, failed), nil
	}
	return "", nil
}
