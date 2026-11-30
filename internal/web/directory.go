package web

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"sync"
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

// directory is what every page reads about a workspace: its people,
// channels, emoji, plan and what works in it. It asks the plugin's
// FactReader and nothing else, and never the platform itself. (Until the
// plugin answers from a stored copy, the answer is kept here for
// directoryAge, which is how often the pickers read today.)
func (a *App) directory(ctx context.Context, workspaceID string) pluginapi.WorkspaceFacts {
	running := a.running(workspaceID)
	if running == nil {
		return pluginapi.WorkspaceFacts{}
	}
	return a.factsFrom(ctx, factSource{ws: running.Entry.Workspace, env: a.factEnv(running.Entry), reader: factReaderOf(running.Entry)})
}

// factReaderOf is a saved workspace's FactReader, nil when its plugin keeps
// no facts. Tests put a fake reader here.
var factReaderOf = func(entry config.Entry) pluginapi.FactReader {
	reader, _ := entry.Plugin.(pluginapi.FactReader)
	return reader
}

// setupWorkspace is the workspace id a page gives, in place of a saved
// one, for the workspace its own visitor is connecting: the pickers and
// "Refresh list" work on the setup screens before anything is saved
// (/api/emoji?workspace=~setup, POST /api/facts/refresh?workspace=~setup).
// No saved workspace can have this id.
const setupWorkspace = "~setup"

// factSource is where one workspace's facts come from: a saved, running
// workspace or one still being set up. reader is nil when the plugin keeps
// no facts.
type factSource struct {
	ws     pluginapi.Workspace
	env    pluginapi.Env
	reader pluginapi.FactReader
	// version changes when a token of a setup is pasted again; what was kept
	// for another version is not used.
	version uint64
	// pending are a setup's tokens that are kept but not in use: real
	// tokens whose app lacks permissions. Only the update panel reads them.
	pending pluginapi.Credentials
}

// updateEnv is env with the pending tokens added, for the update panel:
// what an app lacks is read from every token the person pasted.
func (s factSource) updateEnv() pluginapi.Env {
	if len(s.pending) == 0 {
		return s.env
	}
	env := s.env
	env.Credentials = maps.Clone(s.env.Credentials)
	maps.Copy(env.Credentials, s.pending)
	return env
}

// factsWorkspace is the id this setup's facts are kept under. It is not a
// saved workspace's id and never leaves the server.
func (z *wizard) factsWorkspace() string {
	z.factsOnce.Do(func() { z.factsID = setupWorkspace + ":" + randomToken() })
	return z.factsID
}

// setupSource is the factSource of a setup in progress: the plugin being
// connected, the settings chosen so far and the tokens pasted so far. ok is
// false until a token has been pasted. The caller holds z.mu; nothing in
// the answer is shared with z.
func (a *App) setupSource(z *wizard) (src factSource, ok bool) {
	p, found := pluginapi.Lookup(z.Platform)
	if !found || len(z.Credentials) == 0 {
		return src, false
	}
	settings, _ := json.Marshal(z.Data)
	src.ws = pluginapi.Workspace{ID: z.factsWorkspace(), Platform: z.Platform, Settings: settings}
	src.env = pluginapi.Env{Credentials: maps.Clone(z.Credentials), HTTP: a.opts.HTTP, Facts: a.facts}
	src.reader, _ = p.(pluginapi.FactReader)
	src.version = z.CredentialVersion
	src.pending = maps.Clone(z.Pending)
	return src, true
}

// factSourceOf finds the workspace a page's request names: a running one
// by its id, or with setupWorkspace the one being set up in the visitor's
// session.
func (a *App) factSourceOf(r *http.Request, workspaceID string) (factSource, bool) {
	if workspaceID != setupWorkspace {
		running := a.running(workspaceID)
		if running == nil {
			return factSource{}, false
		}
		return factSource{ws: running.Entry.Workspace, env: a.factEnv(running.Entry), reader: factReaderOf(running.Entry)}, true
	}
	id, _ := a.session(r)
	a.mu.Lock()
	z := a.wizards[id]
	a.mu.Unlock()
	if id == "" || z == nil {
		return factSource{}, false
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	return a.setupSource(z)
}

// factsFrom reads a source, keeping the answer as directory does.
func (a *App) factsFrom(ctx context.Context, src factSource) pluginapi.WorkspaceFacts {
	if src.reader == nil {
		return pluginapi.WorkspaceFacts{}
	}
	key := factsKey{a, src.ws.ID}
	if v, ok := factsCache.Load(key); ok && time.Since(v.(factsAt).at) < directoryAge && v.(factsAt).version == src.version {
		return v.(factsAt).facts
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	facts := src.reader.Facts(ctx, src.ws, src.env)
	factsCache.Store(key, factsAt{time.Now(), facts, src.version})
	return facts
}

// setupDirectory is directory for a workspace that is not saved yet: what
// its plugin's FactReader answers with the tokens pasted so far, so the
// setup screens can show people, emoji, the plan and what works before
// anything is saved. It is empty until a token has been pasted. The caller
// holds z.mu, as every setup handler does.
func (a *App) setupDirectory(ctx context.Context, z *wizard) pluginapi.WorkspaceFacts {
	src, ok := a.setupSource(z)
	if !ok {
		return pluginapi.WorkspaceFacts{}
	}
	return a.factsFrom(ctx, src)
}

// requestDirectory is directory for a page's own request, which may name
// setupWorkspace: what the picker endpoints call, so the same picker works
// on Workflow and on the setup screens.
func (a *App) requestDirectory(r *http.Request, workspaceID string) pluginapi.WorkspaceFacts {
	if workspaceID != setupWorkspace {
		return a.directory(r.Context(), workspaceID)
	}
	src, ok := a.factSourceOf(r, workspaceID)
	if !ok {
		return pluginapi.WorkspaceFacts{}
	}
	return a.factsFrom(r.Context(), src)
}

// forgetSetupFacts drops everything kept for a setup that finished, expired
// or was signed out of. z may be nil.
func (a *App) forgetSetupFacts(z *wizard) {
	if z == nil {
		return
	}
	a.forgetFacts(z.factsWorkspace())
	_ = a.facts.Forget(z.factsWorkspace())
}

type factsKey struct {
	app *App
	id  string
}
type factsAt struct {
	at      time.Time
	facts   pluginapi.WorkspaceFacts
	version uint64
}

var factsCache sync.Map

// forgetFacts drops what directory keeps for a workspace.
func (a *App) forgetFacts(id string) { factsCache.Delete(factsKey{a, id}) }

// factEnv is the environment a FactReader is called with.
func (a *App) factEnv(entry config.Entry) pluginapi.Env {
	return pluginapi.Env{Credentials: a.savedCredentials(entry), HTTP: a.opts.HTTP, Facts: a.facts}
}

// cachedDirectory returns the cached choices of a workspace, fetching them
// when they are older than maxAge (a negative maxAge never fetches).
func (a *App) cachedDirectory(ctx context.Context, entry config.Entry, maxAge time.Duration) ruleDirectory {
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
	a.forgetFacts(id)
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
