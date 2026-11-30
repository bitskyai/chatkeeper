package web

import (
	"context"
	"encoding/json"
	"fmt"

	"maps"
	"net/http"
	"path/filepath"

	"slices"
	"strconv"

	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type simpleRuleView struct {
	Owners                                                                   map[string]bool
	Name, Folder, Who, WhoMode, ChannelMode, Emoji, Minutes, Level, Platform string
	Channels, People, Reactions                                              []pluginapi.Choice
	Selected                                                                 map[string]bool
	SaveFile, Notify, Marker                                                 bool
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
	v := &simpleRuleView{Name: name, Folder: filepath.Join(StorageRoot(a.opts.Home, a.opts.Mode), name), Who: access.Name, WhoMode: "owner", ChannelMode: "auto", Emoji: p.Manifest().Defaults.Trigger, Minutes: "1", Level: access.Level, Platform: p.Manifest().Name, Selected: map[string]bool{"auto": true}, SaveFile: true, Notify: true, Marker: true}
	if v.Who == "" {
		v.Who = "you"
	}
	if access.Who.UserID == "" {
		v.WhoMode = "any"
	}
	choices, err := core.Call(ctx, 15*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return hook.SetupRule(c, state, nil, env) })
	v.Channels = choices.Choices
	if r.URL.Path == "/setup/channels" {
		a.render(w, page{Simple: true, Title: "Your rule", Kind: "simple-rule", CSRF: csrf, Rule: v})
		return
	}
	// Reuse the plugin's reaction picker without introducing platform vocabulary.
	for _, step := range p.SetupFlow() {
		if step.ID == "trigger" && step.Prepare != nil {
			res, e := core.Call(ctx, 10*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return step.Prepare(c, state, env) })
			if e == nil {
				v.Reactions = res.Choices
			}
			break
		}
	}
	v.People, _ = core.Call(ctx, 10*time.Second, func(c context.Context) ([]pluginapi.Choice, error) { return hook.SetupPeople(c, state, env) })
	pg := page{Simple: true, Title: "Your rule", Kind: "simple-rule", Body: "This is what ChatKeeper will do. Change anything, or just continue.", CSRF: csrf, Step: 2, Steps: 3, Rule: v, Platform: p.Manifest().Name}
	if err != nil {
		pg.Error = "Could not read your channels. Try again."
	}
	if r.URL.Path == "/setup/channels" {
		a.render(w, pg)
		return
	}
	if r.Method == "POST" {
		a.installMu.Lock()
		defer a.installMu.Unlock()
		if r.FormValue("workspace") != "" {
			v.Name = r.FormValue("workspace")
		}
		if r.FormValue("storage") != "" {
			v.Folder = r.FormValue("storage")
		}
		if r.FormValue("reactions") != "" {
			v.Emoji = r.FormValue("reactions")
		}
		if r.FormValue("minutes") != "" {
			v.Minutes = r.FormValue("minutes")
		}
		v.WhoMode = r.FormValue("who")
		if v.WhoMode != "any" {
			v.WhoMode = "owner"
		}
		if access.Who.UserID == "" {
			v.WhoMode = "any"
		}
		v.ChannelMode = r.FormValue("channel_mode")
		if v.ChannelMode != "pick" {
			v.ChannelMode = "auto"
		}
		v.Owners = map[string]bool{}
		for _, owner := range r.Form["owners"] {
			v.Owners[owner] = true
		}
		v.SaveFile = r.FormValue("save_file") == "on"
		v.Notify = r.FormValue("notify") == "on"
		v.Marker = r.FormValue("marker") == "on"
		channels := r.Form["channels"]
		if r.FormValue("channel_mode") != "pick" {
			channels = []string{"auto"}
		}
		v.Selected = map[string]bool{}
		for _, ch := range channels {
			v.Selected[ch] = true
		}
		minutes, e := strconv.Atoi(v.Minutes)
		after := r.FormValue("after_archive")
		if access.Level == "none" {
			after = AfterArchiveKeep
		}
		switch {
		case after != AfterArchiveDelete && after != AfterArchiveKeep:
			pg.Error = "Choose Keep this on and continue, or Archive only."
		case !workspacePattern.MatchString(v.Name):
			pg.Error = "Use lowercase letters, numbers, underscores or hyphens for the workspace name."
		case e != nil || !slices.Contains([]int{0, 1, 10, 60, 1440}, minutes):
			pg.Error = "Choose a listed number of minutes."
		case a.opts.Mode == "server" && !confined(StorageRoot(a.opts.Home, a.opts.Mode), v.Folder):
			pg.Error = "Choose a folder inside the server data root."
		default:
			for _, running := range a.Manager.List() {
				if running.Entry.Workspace.ID == v.Name {
					pg.Error = "This workspace name is already in use. Choose another name."
				}
			}
			if pg.Error == "" {
				input, _ := json.Marshal(map[string]any{"channels": channels, "reactions": []string{v.Emoji}, "match": "any"})
				result, e := core.Call(ctx, 15*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return hook.SetupRule(c, state, input, env) })
				if e != nil || !result.OK {
					pg.Error = "Could not save your choices. Check the channels and emoji, then try again."
					pg.Messages = result.Messages
				} else if e = z.merge(result.Data); e != nil {
					pg.Error = "Could not save your choices."
				} else {
					draft := Draft{ID: v.Name, Storage: v.Folder, Data: z.Data, Credentials: z.Credentials, References: z.References}
					entry, e := BuildEntry(ctx, p, draft)
					if e == nil {
						e = applyInstallDefaults(ctx, p, entry, z.Credentials, a.opts.HTTP, after)
					}
					if e == nil {
						wf := entry["workflow"].(map[string]any)
						wf["save_file"].(map[string]any)["enabled"] = v.SaveFile
						notify := wf["notify"].(map[string]any)
						notify["enabled"] = v.Notify && notify["reaction"] != "" && notify["reaction"] != nil
						del := wf["delete"].(map[string]any)
						del["undo_minutes"] = minutes
						if !v.Marker {
							delete(del, "marker")
						}
						tr := entry["trigger"].(map[string]any)
						who := r.FormValue("who")
						if who == "any" {
							tr["who"] = "any"
						}
						owners := []string{}
						if access.Who.UserID != "" {
							owners = append(owners, access.Who.UserID)
						}
						for _, person := range r.Form["owners"] {
							for _, known := range v.People {
								if known.ID == person && !slices.Contains(owners, person) {
									owners = append(owners, person)
								}
							}
						}
						if len(owners) > 0 {
							tr["owners"] = owners
							if who != "any" {
								tr["who"] = "owner"
							}
						}
						if after == AfterArchiveDelete {
							entry["cleanup"].(map[string]any)["approval"].(map[string]any)["owners"] = owners
						}
						if !config.Writable(a.opts.Config) {
							e = fmt.Errorf("managed configuration")
						} else {
							e = SaveEntry(a.opts.Config, a.Secrets, p, draft, entry)
						}
					}
					if e == nil {
						e = a.Manager.Reload()
						if e == nil {
							a.reconcileBuiltin()
						}
					}
					if e != nil {
						pg.Error = "Could not save this workspace. Check the connection and folder, then try again."
					} else {
						z.Workspace = v.Name
						z.Step = 2
						z.TestStarted = time.Now()
						a.persist(id, z)
						http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
						return
					}
				}
			}
		}
	}
	a.redactPage(&pg, z.Credentials)
	a.render(w, pg)
}
