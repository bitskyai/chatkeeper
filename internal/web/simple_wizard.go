package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
type simpleTryView struct {
	Emoji, Channel, Message string
	Poll                    bool
	Posted                  bool
	Runs                    []simpleRun
}
type simpleRun struct {
	Label, URL, Delete, Channel, Root string
	Pending, CanDeleteNow             bool
}

var slugSeparators = regexp.MustCompile(`[^a-z0-9_-]+`)

func workspaceSlug(name string) string {
	s := strings.Trim(slugSeparators.ReplaceAllString(strings.ToLower(name), "-"), "-_")
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-_")
	}
	if s == "" {
		return "workspace"
	}
	if slices.Contains([]string{"api", "healthz", "mcp", "view"}, s) {
		return "team-" + s
	}
	return s
}
func (a *App) simpleSetup(w http.ResponseWriter, r *http.Request, id, csrf string, z *wizard, p pluginapi.Plugin) bool {
	if r.URL.Path == "/setup/back" && r.Method == "POST" && z.Workspace == "" {
		z.Step = 0
		http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
		return true
	}
	if r.URL.Path == "/setup/finish" && r.Method == "POST" {
		if z.Workspace == "" {
			http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
			return true
		}
		for _, running := range a.Manager.List() {
			if running.Entry.Workspace.ID == z.Workspace {
				running.Runtime.SetSetupPolling(time.Time{})
			}
		}
		return false
	}
	if (r.URL.Path == "/setup/post-test" || r.URL.Path == "/setup/run") && z.Workspace == "" {
		http.Error(w, "Save your rule first.", http.StatusBadRequest)
		return true
	}
	if r.URL.Path != "/setup/step" && r.URL.Path != "/setup/channels" && r.URL.Path != "/setup/post-test" && r.URL.Path != "/setup/run" {
		http.NotFound(w, r)
		return true
	}
	if z.Workspace != "" {
		a.simpleTry(w, r, csrf, z, p)
		return true
	}
	a.simpleRule(w, r, id, csrf, z, p)
	return true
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

func (a *App) simpleTry(w http.ResponseWriter, r *http.Request, csrf string, z *wizard, p pluginapi.Plugin) {
	v := &simpleTryView{Emoji: p.Manifest().Defaults.Trigger, Poll: time.Since(z.TestStarted) < 5*time.Minute, Posted: z.TestPosted}
	pg := page{Simple: true, Title: "Try it", Kind: "simple-try", CSRF: csrf, Step: 3, Steps: 3, Try: v, Platform: p.Manifest().Name}
	for _, running := range a.Manager.List() {
		if running.Entry.Workspace.ID != z.Workspace {
			continue
		}
		if v.Poll {
			until := time.Now().Add(12 * time.Second)
			if limit := z.TestStarted.Add(5 * time.Minute); limit.Before(until) {
				until = limit
			}
			running.Runtime.SetSetupPolling(until)
		}
		ws := running.Entry.Workspace
		if r.URL.Path == "/setup/run" && r.Method == "POST" {
			action := r.FormValue("action")
			if action != "keep" && action != "delete_now" {
				http.Error(w, "Choose a listed action.", http.StatusBadRequest)
				return
			}
			if err := a.pendingDeleteAction(r.Context(), ws.ID, pluginapi.Key{Channel: r.FormValue("channel"), RootTS: r.FormValue("root")}, action); err != nil {
				pg.Error = "Could not change this thread. Refresh and try again."
			}
		}
		if len(ws.Trigger.Reactions) > 0 {
			v.Emoji = ws.Trigger.Reactions[0]
		}
		channels := ws.Channels
		if ws.AutoChannels {
			state := pluginapi.SetupState{}
			for k, v := range z.Data {
				state[k] = append(json.RawMessage(nil), v...)
			}
			env := pluginapi.Env{Credentials: maps.Clone(z.Credentials), HTTP: a.opts.HTTP}
			res, e := core.Call(r.Context(), 10*time.Second, func(c context.Context) (pluginapi.StepResult, error) {
				return p.(pluginapi.SimpleSetup).SetupRule(c, state, nil, env)
			})
			if e == nil {
				for _, ch := range res.Choices {
					if ch.Group == "member" {
						channels = append(channels, ch.ID)
					}
				}
			}
		}
		channel := ""
		if len(channels) > 0 {
			channel = channels[0]
			v.Channel = channelLabel(running, channel)
		}
		if r.Method == "POST" && r.URL.Path == "/setup/post-test" && !z.TestPosted {
			if channel == "" {
				pg.Error = "Pick a channel before posting a test thread."
			} else {
				e := core.Guard(r.Context(), 15*time.Second, func(c context.Context) error {
					return p.(pluginapi.SimpleSetup).PostTestThread(c, ws, pluginapi.Env{Credentials: z.Credentials, HTTP: a.opts.HTTP}, channel)
				})
				if e != nil {
					pg.Error = "Could not post a test thread. Check the channel and try again."
				} else {
					z.TestPosted = true
					v.Posted = true
				}
			}
		}
		for _, row := range a.recentRuns(r.Context(), running, 5) {
			item := simpleRun{Label: strings.Split(row.Label, " · ")[0], URL: row.URL, Channel: row.Channel, Root: row.Root, Pending: row.Pending, CanDeleteNow: row.CanDeleteNow}
			if title := a.rootTitle(r.Context(), running, pluginapi.Key{Channel: row.Channel, RootTS: row.Root}); title != "" {
				item.Label = title
			}
			var raw string
			if a.db.QueryRow("SELECT state FROM builtin_workflow_runs WHERE workspace=? AND channel=? AND root=?", ws.ID, row.Channel, row.Root).Scan(&raw) == nil {
				var state runState
				_ = json.Unmarshal([]byte(raw), &state)
				if d := state.Steps[stepDelete]; d != nil {
					switch d.Status {
					case statusDone:
						item.Delete = "Deleted ✓"
					case statusScheduled:
						seconds := max(int(time.Until(time.Unix(d.Due, 0)).Seconds()), 0)
						item.Delete = fmt.Sprintf("Deleting in %d:%02d", seconds/60, seconds%60)
					case statusSkipped:
						item.Delete = "Kept in " + p.Manifest().Name
					case statusFailed:
						item.Delete = "Could not delete. Your saved copy is safe."
					}
				}
			}
			v.Runs = append(v.Runs, item)
		}
		if !running.Runtime.Health().Realtime {
			v.Message = "React on the first message of the thread."
		}
	}
	a.render(w, pg)
}

func simpleTemplateFuncs() template.FuncMap {
	return template.FuncMap{"minutes": func() []string { return []string{"0", "1", "10", "60", "1440"} }, "delay": delayLabel, "recent": recentList, "rulesURL": rulesURL, "connectURL": connectURL, "emoji": func(name string) string {
		if name == "file_cabinet" {
			return "🗄️"
		}
		return ":" + name + ":"
	}}
}

// delayLabel names an undo window in words: 1 minute, 10 minutes, 1 hour, 1 day.
func delayLabel(minutes string) string {
	switch minutes {
	case "1":
		return "1 minute"
	case "60":
		return "1 hour"
	case "1440":
		return "1 day"
	}
	return minutes + " minutes"
}
