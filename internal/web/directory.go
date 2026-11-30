package web

import (
	"context"
	"encoding/json"

	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// ruleDirectory caches the people, channels and emoji the controls offer.
type ruleDirectory struct {
	at                          time.Time
	people, channels, reactions []pluginapi.Choice
}

const directoryAge = time.Minute

func setupState(ws pluginapi.Workspace) pluginapi.SetupState {
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(ws.Settings, &raw)
	return pluginapi.SetupState(raw)
}

// directory returns the cached choices of a workspace, fetching them when
// they are older than maxAge (a negative maxAge never fetches).
func (a *App) directory(ctx context.Context, entry config.Entry, maxAge time.Duration) ruleDirectory {
	id := entry.Workspace.ID
	a.probeMu.Lock()
	d := a.dirs[id]
	a.probeMu.Unlock()
	if d != nil && (maxAge < 0 || time.Since(d.at) < maxAge) {
		return *d
	}
	if maxAge < 0 {
		return ruleDirectory{}
	}
	next := ruleDirectory{at: time.Now()}
	env := pluginapi.Env{Credentials: a.savedCredentials(entry), HTTP: a.opts.HTTP}
	state := setupState(entry.Workspace)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if hook, ok := entry.Plugin.(pluginapi.SimpleSetup); ok {
		if res, e := core.Call(ctx, 15*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return hook.SetupRule(c, state, nil, env) }); e == nil {
			for _, ch := range res.Choices {
				if ch.ID != "auto" {
					next.channels = append(next.channels, ch)
				}
			}
		}
		next.people, _ = core.Call(ctx, 10*time.Second, func(c context.Context) ([]pluginapi.Choice, error) { return hook.SetupPeople(c, state, env) })
	} else if cc, ok := entry.Plugin.(pluginapi.CleanupConfigurator); ok {
		if setup, e := core.Call(ctx, 15*time.Second, func(c context.Context) (pluginapi.CleanupSetup, error) {
			return cc.CleanupSetup(c, entry.Workspace, env)
		}); e == nil {
			next.people, next.channels, next.reactions = setup.Members, setup.Channels, setup.Reactions
		}
	}
	for _, step := range entry.Plugin.SetupFlow() {
		if step.ID == "trigger" && step.Prepare != nil {
			if res, e := core.Call(ctx, 10*time.Second, func(c context.Context) (pluginapi.StepResult, error) { return step.Prepare(c, state, env) }); e == nil && len(res.Choices) > 0 {
				next.reactions = res.Choices
			}
			break
		}
	}
	a.probeMu.Lock()
	if a.dirs == nil {
		a.dirs = map[string]*ruleDirectory{}
	}
	a.dirs[id] = &next
	a.probeMu.Unlock()
	return next
}

func (a *App) forgetDirectory(id string) {
	a.probeMu.Lock()
	delete(a.dirs, id)
	a.probeMu.Unlock()
}

// installerOf is the person whose token deletes: the verified owner of the
// saved user token, never inferred from the archive or delete owners. It is
// empty while that identity is unknown.
func installerOf(access pluginapi.DeleteAccess) string {
	return access.Who.UserID
}

// shownInstaller is who the Rules page and the sentence call "you". While
// the token's owner is still unknown (the probe has not answered yet) it is
// the first archive owner, which is where setup and Rules write the
// installer. It is for display only: what a save may change still follows
// installerOf.
func shownInstaller(ws pluginapi.Workspace, access pluginapi.DeleteAccess) (id string, inferred bool) {
	if id = installerOf(access); id == "" && len(ws.Trigger.Owners) > 0 {
		return ws.Trigger.Owners[0], true
	}
	return id, false
}

// deleters are the people whose reaction deletes: the cleanup owners, or
// the trigger owners while delete is off.
func deleters(ws pluginapi.Workspace) []string {
	if ap := ws.CleanupApproval(); len(ap.Owners) > 0 {
		return ap.Owners
	}
	return ws.Trigger.Owners
}
