package web

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// ruleDirectory is the people, channels and emoji the controls offer, as
// the workspace's facts list them.
type ruleDirectory struct {
	at                          time.Time
	people, channels, reactions []pluginapi.Choice
}

// directoryAge is how long a directory put aside by hand is used.
const directoryAge = time.Minute

// factsAge is how long one answer of the plugin serves the page being
// built, so a page that asks several times builds its lists once. The
// facts themselves are kept by the plugin, each kind for its own time.
const factsAge = 2 * time.Second

// hostNow is the clock of what is kept here; tests move it.
var hostNow = time.Now

func setupState(ws pluginapi.Workspace) pluginapi.SetupState {
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(ws.Settings, &raw)
	return pluginapi.SetupState(raw)
}

// directory is what every page reads about a workspace: its people,
// channels, emoji, plan and what works in it. It asks the plugin's
// FactReader and nothing else, and never the platform itself. The plugin
// answers from its stored copy; only the very first read of a workspace
// waits for the lists to arrive.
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

// factsFrom reads a source. The very first read of a workspace waits for
// its lists; every later one is answered from what the plugin has stored.
func (a *App) factsFrom(ctx context.Context, src factSource) pluginapi.WorkspaceFacts {
	return a.factsRead(ctx, src, true)
}

// factsNow is factsFrom for a page that must never wait, such as Home and
// its poll: it shows what is stored, however little that is yet.
func (a *App) factsNow(ctx context.Context, src factSource) pluginapi.WorkspaceFacts {
	return a.factsRead(ctx, src, false)
}

func (a *App) factsRead(ctx context.Context, src factSource, wait bool) pluginapi.WorkspaceFacts {
	if src.reader == nil {
		return pluginapi.WorkspaceFacts{}
	}
	if !wait {
		// Read the live snapshot, bypassing page answers cached before a
		// background refresh finished. An ended context prevents waiting.
		ended, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
		defer cancel()
		return src.reader.Facts(ended, src.ws, src.env)
	}
	key := factsKey{a, src.ws.ID}
	if v, ok := factsCache.Load(key); ok {
		kept := v.(factsAt)
		if kept.version != src.version {
			// A token was pasted again: nothing read with the old one counts.
			_ = a.facts.Forget(src.ws.ID)
		} else if age := hostNow().Sub(kept.at); age >= 0 && age < factsAge {
			return kept.facts
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	facts := src.reader.Facts(ctx, src.ws, src.env)
	factsCache.Store(key, factsAt{hostNow(), facts, src.version})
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

// cachedDirectory is the workspace's people, channels and emoji as choices,
// from its facts. It never calls the platform. With a negative maxAge it
// never waits either: it answers with what is stored, which is nothing
// until the first read has finished.
func (a *App) cachedDirectory(ctx context.Context, entry config.Entry, maxAge time.Duration) ruleDirectory {
	id := entry.Workspace.ID
	a.probeMu.Lock()
	d := a.dirs[id]
	a.probeMu.Unlock()
	if d != nil && (maxAge < 0 || time.Since(d.at) < maxAge) {
		return *d
	}
	reader, ok := entry.Plugin.(pluginapi.FactReader)
	if !ok {
		return ruleDirectory{}
	}
	src := factSource{ws: entry.Workspace, env: a.factEnv(entry), reader: reader}
	var facts pluginapi.WorkspaceFacts
	if maxAge < 0 {
		facts = a.factsNow(ctx, src)
	} else {
		facts = a.factsFrom(ctx, src)
	}
	return directoryOf(facts)
}

// directoryOf turns facts into the choices the controls list.
func directoryOf(facts pluginapi.WorkspaceFacts) ruleDirectory {
	out := ruleDirectory{at: facts.FetchedAt[pluginapi.FactPeople], channels: facts.Channels}
	for _, p := range facts.People {
		c := pluginapi.Choice{ID: p.ID, Label: p.Label, Title: p.Title}
		if p.Kind == pluginapi.KindBot {
			c.Group = pluginapi.KindBot
		}
		out.people = append(out.people, c)
	}
	for _, e := range facts.Emoji {
		out.reactions = append(out.reactions, pluginapi.Choice{ID: e.Name, Label: ":" + e.Name + ":", Glyph: e.Glyph, Image: e.Image, Group: e.Group, Keywords: strings.Join(e.Keywords, " ")})
	}
	return out
}

// forgetDirectory drops everything kept about a workspace whose tokens or
// channels changed; the next read starts from nothing.
func (a *App) forgetDirectory(id string) {
	a.probeMu.Lock()
	delete(a.dirs, id)
	a.probeMu.Unlock()
	a.forgetFacts(id)
	if a.facts != nil {
		_ = a.facts.Forget(id)
	}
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
