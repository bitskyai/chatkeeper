package web

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The dashboard names what is wrong in plain words, at most two problems,
// worst first, each with one way to fix it (docs/design/simple-setup.md §5).
// A background probe asks the plugin whether the platform still accepts the
// saved credentials and whether the app can still read the chosen channels.
// The plugin answers from its stored facts, so a probe never calls the
// platform: however many pages are open, the platform is asked once per
// "kept for" time of each fact.

// probeEvery is how old a probe may be before the dashboard reads the
// stored facts again.
var probeEvery = 10 * time.Second

// probeTimeout bounds one probe.
const probeTimeout = 10 * time.Second

type probeState struct {
	at      time.Time
	running bool
	done    bool
	health  pluginapi.Health
	// access is what the saved user token can delete; checked only when
	// the plugin can tell.
	access    pluginapi.DeleteAccess
	hasAccess bool
	hasToken  bool
	// folder is false when the archive folder cannot be written.
	folder bool
}

// problemCard is one dashboard problem with its fix.
type problemCard struct {
	Text string
	// Code is the platform's error code, shown in small print.
	Code string
	Fix  []fixAction
	// Soft problems say what is off without changing the status word:
	// the workspace still does what its rule says.
	Soft bool
}

// fixAction is a link, a form post, or text to copy.
type fixAction struct {
	Label, URL      string
	Post, Action    string
	Channel, Root   string
	Copy, CopyID    string
	Secondary       bool
	Workspace, CSRF string
	// From is the page a form post is shown on, which is where its answer
	// returns to (see back).
	From string
	// External links open the platform's own pages in a new tab.
	External bool
}

// fixesFrom is fix with every form post saying it is shown on the page
// from. It copies, so cards and rows shared between requests stay as they
// were.
func fixesFrom(from string, fix []fixAction) []fixAction {
	out := make([]fixAction, len(fix))
	for i, f := range fix {
		if f.Post != "" {
			f.From = from
		}
		out[i] = f
	}
	return out
}

// cardsFrom is cards with their form posts saying they are shown on from.
func cardsFrom(from string, cards []problemCard) []problemCard {
	out := make([]problemCard, len(cards))
	for i, c := range cards {
		c.Fix = fixesFrom(from, c.Fix)
		out[i] = c
	}
	return out
}

// savedCredentials resolves the workspace's saved credentials, including the
// user token, without ever showing them.
func (a *App) savedCredentials(entry config.Entry) pluginapi.Credentials {
	out := pluginapi.Credentials{}
	var raw map[string]any
	_ = json.Unmarshal(entry.Workspace.Settings, &raw)
	for _, f := range schemaFields(entry.Plugin.CredentialSchema()) {
		if v := entry.Credentials[f.Name]; v != "" {
			out[f.Name] = v
			continue
		}
		if name := credentialReference(entry.Plugin, raw, f.Name); name != "" {
			if v, _, _ := a.Secrets.Get(name); v != "" {
				out[f.Name] = v
			}
		}
	}
	if out["cleanup_token"] == "" && entry.Workspace.Cleanup.TokenEnv != "" {
		if v, _, _ := a.Secrets.Get(entry.Workspace.Cleanup.TokenEnv); v != "" {
			out["cleanup_token"] = v
		}
	}
	return out
}

// probe returns the last probe of the workspace and starts a new one in the
// background when it is older than probeEvery.
func (a *App) probe(running *app.Running) probeState {
	id := running.Entry.Workspace.ID
	a.probeMu.Lock()
	defer a.probeMu.Unlock()
	if a.probes == nil {
		a.probes = map[string]*probeState{}
	}
	p := a.probes[id]
	if p == nil {
		p = &probeState{folder: true}
		a.probes[id] = p
	}
	if !p.running && time.Since(p.at) >= probeEvery {
		p.running = true
		entry := running.Entry
		go a.runProbe(id, entry)
	}
	return *p
}

func (a *App) runProbe(id string, entry config.Entry) {
	ctx, cancel := context.WithTimeout(a.ctx, probeTimeout)
	defer cancel()
	env := a.factEnv(entry)
	creds := env.Credentials
	next := probeState{folder: true}
	if _, fresh := probeFresh.LoadAndDelete(factsKey{a, id}); fresh {
		// Something was just changed: read again now, so a problem that was
		// fixed is not shown from an older answer.
		if reader, ok := entry.Plugin.(pluginapi.FactReader); ok {
			for _, kind := range []pluginapi.FactKind{pluginapi.FactIdentity, pluginapi.FactAdmin, pluginapi.FactHealth} {
				_ = reader.Refresh(ctx, entry.Workspace, env, kind)
			}
			a.forgetFacts(id)
		}
	}
	if hp, ok := entry.Plugin.(pluginapi.HealthProber); ok {
		next.health, _ = core.Call(ctx, probeTimeout, func(c context.Context) (pluginapi.Health, error) {
			return hp.ProbeHealth(c, entry.Workspace, env), nil
		})
	}
	next.hasToken = creds["cleanup_token"] != ""
	if da, ok := entry.Plugin.(pluginapi.DeleteAccessor); ok && !next.health.Rejected {
		next.access, _ = core.Call(ctx, probeTimeout, func(c context.Context) (pluginapi.DeleteAccess, error) {
			return da.DeleteAccess(c, entry.Workspace, env, creds["cleanup_token"]), nil
		})
		next.hasAccess = ctx.Err() == nil
	}
	if s, e := os.Stat(entry.Workspace.Storage); e != nil || !s.IsDir() || s.Mode().Perm()&0200 == 0 {
		next.folder = false
	}
	next.at, next.done = time.Now(), true
	a.probeMu.Lock()
	defer a.probeMu.Unlock()
	if a.probes == nil {
		a.probes = map[string]*probeState{}
	}
	// A forgotten probe (settings changed meanwhile) is not reinstated.
	if cur := a.probes[id]; cur != nil && cur.running {
		a.probes[id] = &next
	}
}

// forgetProbe drops a workspace's probe after its credentials or channels
// changed, so the dashboard never shows a problem that was just fixed.
func (a *App) forgetProbe(id string) {
	a.probeMu.Lock()
	defer a.probeMu.Unlock()
	delete(a.probes, id)
	probeFresh.Store(factsKey{a, id}, true)
}

// probeFresh marks the workspaces whose next probe reads the platform again
// instead of the stored facts.
var probeFresh sync.Map

// capabilityOf finds one line of a capability report.
func capabilityOf(list []pluginapi.Capability, key string, states ...string) (pluginapi.Capability, bool) {
	for _, c := range list {
		if c.Key == key && (len(states) == 0 || slices.Contains(states, c.State)) {
			return c, true
		}
	}
	return pluginapi.Capability{}, false
}

// deleteOn reports whether the workspace deletes marked threads.
func deleteOn(ws pluginapi.Workspace) bool {
	return ws.Builtin() && ws.Workflow.Delete.Enabled && ws.Cleanup.Enabled
}

// deletesAny reports whether anything deletes from the platform without a
// person asking each time: the built-in Delete step, an older batch
// schedule, or the platform's own automation steps. All of them need
// cleanup on, so Delete off turns cleanup off.
func deletesAny(ws pluginapi.Workspace) bool {
	return ws.Cleanup.Enabled && (deleteOn(ws) || ws.Cleanup.Every > 0 || !ws.Builtin() && ws.WorkflowSteps)
}

// problems lists what keeps the workspace from doing what its rule says,
// worst first, at most two. works is the workspace's capability report:
// where it has a sentence for a problem, that sentence is the one shown.
func (a *App) problems(running *app.Running, p probeState, csrf string, works []pluginapi.Capability) []problemCard {
	ws := running.Entry.Workspace
	said := func(key, state, fallback string) string {
		if c, ok := capabilityOf(works, key, state); ok && c.Why != "" {
			return c.Why
		}
		return fallback
	}
	platform := running.Entry.Plugin.Manifest().Name
	cards := []problemCard{}
	add := func(text string, fix ...fixAction) {
		for i := range fix {
			fix[i].Workspace, fix[i].CSRF = ws.ID, csrf
		}
		cards = append(cards, problemCard{Text: text, Fix: fix})
	}
	if p.done && p.health.Rejected {
		add(said("save", pluginapi.CapabilityUnavailable, platform+" no longer accepts ChatKeeper's token."), fixAction{Label: "Paste a new token", URL: connectURL(ws.ID)})
	}
	if p.done && p.hasAccess && deleteOn(ws) && p.access.Level == "none" {
		add(said("delete_all", pluginapi.CapabilityUnavailable, "ChatKeeper can save threads but can't delete them."), fixAction{Label: "Paste your token", URL: connectURL(ws.ID)})
	}
	if p.done && p.hasAccess && deleteOn(ws) && p.access.Level == "own" && ws.Cleanup.AllowOthers {
		add(said("delete_all", pluginapi.CapabilityLimited, "You're no longer a "+platform+" admin, so only your own messages can be deleted."), fixAction{Label: "Ask an admin", Copy: "Please make me a " + platform + " admin again, or run ChatKeeper setup as an admin, so ChatKeeper can delete whole threads that I mark.", CopyID: "ask-admin-" + ws.ID})
	}
	live := a.liveProblems(running)
	for _, c := range live {
		if !c.Soft {
			add(c.Text, c.Fix...)
			cards[len(cards)-1].Code = c.Code
		}
	}
	if p.done {
		if len(p.health.Missing) > 0 {
			// One card for the first channel; joining fixes the rest the same way.
			ch := p.health.Missing[0]
			label := channelLabel(running, ch.ID)
			if ch.Name != "" {
				label = "#" + ch.Name
			}
			text := "ChatKeeper isn't in the channel " + label + " any more."
			if label == "a channel" {
				text = "ChatKeeper isn't in one of its channels any more."
			}
			add(text, fixAction{Label: "Fix", URL: "/workflow?" + url.Values{"workspace": {ws.ID}, "join": {ch.ID}}.Encode()})
		}
	}
	// The workflow watches every channel ChatKeeper is in and it is in none:
	// nothing can start it. The capability report knows from the stored
	// channel list, before the first probe is back, and says how to add it.
	if c, ok := capabilityOf(works, "channels", pluginapi.CapabilityUnavailable); ok {
		text := "ChatKeeper isn't in any channel yet."
		if c.Why != "" {
			text = c.Why
		}
		add(text, fixAction{Label: "Pick channels", URL: "/workflow?" + url.Values{"workspace": {ws.ID}, "open": {"channels"}}.Encode()})
	}
	if tripped, n := a.brake(ws.ID); tripped {
		add(core.Plural(max(n, 1), "thread is", "threads are")+" queued for deletion.",
			fixAction{Label: "Delete them", Post: "/workflow/brake", Action: brakeDelete},
			fixAction{Label: "Keep them all", Post: "/workflow/brake", Action: brakeKeep, Secondary: true})
	}
	if n := a.waitingCount(ws.ID); n > 0 {
		add(core.Plural(n, "thread is", "threads are")+" waiting for your OK.",
			fixAction{Label: "Review", URL: activityFilter{Workspace: ws.ID, Waiting: true}.url(nil) + "#workspace-" + ws.ID})
	}
	if k, ok := a.failingDelete(ws.ID); ok {
		title := a.rootTitle(a.ctx, running, k)
		if title == "" {
			title = "a thread"
		} else {
			title = "“" + title + "”"
		}
		add(platform+" refused to delete "+title+".", fixAction{Label: "Try again", Post: "/workflow/run", Action: runRetry, Channel: k.Channel, Root: k.RootTS})
	}
	if text, fix, ok := a.scheduledProblem(ws); ok {
		add(text, fix)
	}
	if p.done && !p.folder {
		add("ChatKeeper can't write to the archive folder.", fixAction{Label: "Open Settings", URL: "/settings/#workspace-" + ws.ID})
	}
	if legacy := legacySettings(ws); len(legacy) > 0 && ws.Cleanup.Enabled {
		add("This workspace uses older delete settings ("+legacySummary(ws)+").", fixAction{Label: "Use recommended settings", URL: "/workflow?" + url.Values{"workspace": {ws.ID}, "open": {"more"}}.Encode()})
	}
	for _, c := range live {
		if c.Soft {
			cards = append(cards, c)
		}
	}
	if len(cards) > 2 {
		cards = cards[:2]
	}
	return cards
}

// liveProblems says, in one line each, that the live connection is off:
// its token was never pasted, or the platform does not accept it. Each
// links to the paste box. Home and Rules both show them.
func (a *App) liveProblems(running *app.Running) []problemCard {
	ws := running.Entry.Workspace
	if running.Paused || running.Suspended {
		return nil
	}
	cards := []problemCard{}
	fix := func(step pluginapi.SetupStep) []fixAction {
		if step.UpgradeFix == "" || !config.Writable(a.opts.Config) {
			return nil
		}
		return []fixAction{{Label: step.UpgradeFix, URL: "/settings/connect?" + url.Values{"workspace": {ws.ID}, "step": {step.ID}}.Encode(), Workspace: ws.ID}}
	}
	missing := a.missingUpgrades(running)
	for _, step := range missing {
		if step.UpgradeNeed != "" {
			// The rule still runs, only slower; steps instead of the rule
			// do not run at all.
			cards = append(cards, problemCard{Text: step.UpgradeNeed, Fix: fix(step), Soft: ws.Builtin()})
		}
	}
	if failure := running.Runtime.Health().RealtimeFailure; failure.Text != "" && len(missing) == 0 {
		card := problemCard{Text: failure.Text, Code: failure.Code}
		for _, l := range failure.Links {
			card.Fix = append(card.Fix, fixAction{Label: l.Label, URL: l.URL, External: true, Secondary: failure.Paste})
		}
		// The paste box only when a new token is the fix.
		if failure.Paste {
			for _, step := range running.Entry.Plugin.SetupFlow() {
				if step.Upgrade != "" && step.UpgradeFix != "" {
					card.Fix = append(card.Fix, fix(step)...)
					break
				}
			}
		}
		cards = append(cards, card)
	}
	return cards
}

// hard reports whether any card is more than a note.
func hard(cards []problemCard) bool {
	for _, c := range cards {
		if !c.Soft {
			return true
		}
	}
	return false
}

// failingDelete finds a thread whose delete failed for good.
func (a *App) failingDelete(ws string) (pluginapi.Key, bool) {
	var k pluginapi.Key
	e := a.db.QueryRow(`SELECT channel,root FROM builtin_workflow_runs WHERE workspace=? AND json_extract(state,'$.steps.delete.status')='failed' AND coalesce(json_extract(state,'$.steps.delete.final'),0)=1 ORDER BY updated DESC LIMIT 1`, ws).Scan(&k.Channel, &k.RootTS)
	return k, e == nil
}

// status is the workspace's one-word state: Working · instant, Working ·
// checks every N, Paused (also while every workflow step is off), Slowed
// down, Needs attention or Not connected.
type status struct {
	Word, Kind string
	// Instant is the plugin's "Make it instant" link while polling.
	Instant, InstantLabel string
	// Until is when a slow-down ends, for the status word.
	Until *clockTime
	// Slow is the slow-down line; nil while the platform lets us work.
	Slow *slowView
	// Works is the workspace's capability report.
	Works []pluginapi.Capability
	// Quiet is the one calm line under the sentence: what ChatKeeper cannot
	// see yet and where to fix it.
	Quiet *pluginapi.Capability
}

// clockTime is a time of day for a person, with the full moment behind it.
type clockTime struct{ Clock, ISO, Local string }

func clockOf(t time.Time) *clockTime {
	return &clockTime{Clock: t.Local().Format("3:04 PM"), ISO: t.UTC().Format(time.RFC3339), Local: t.Local().Format("Mon 2 Jan 2006, 15:04:05 MST")}
}

// slowView is the line shown while the platform asked ChatKeeper to wait.
type slowView struct {
	Rate     pluginapi.RateState
	Platform string
	Until    *clockTime
	// In is the wait in words: "40 seconds".
	In string
	// Hint is what usually causes it and its fix, when it keeps happening.
	Hint *pluginapi.Capability
	// Every and Why say that checking was stretched, and why.
	Every, Why string
}

// waitWords says a wait in words: "40 seconds", "1 minute", "3 minutes".
func waitWords(d time.Duration) string {
	if d < time.Minute {
		return core.Plural(max(int(d.Round(time.Second)/time.Second), 1), "second", "seconds")
	}
	return core.Plural(int(d.Round(time.Minute)/time.Minute), "minute", "minutes")
}

// slowdown builds the slow-down line from the workspace's facts; nil when
// nothing is waiting and checking is at its usual pace.
func slowdown(facts pluginapi.WorkspaceFacts, platform string, now time.Time) *slowView {
	waiting := facts.Rate.Until.After(now)
	if !waiting && facts.Rate.CaptureWhy == "" {
		return nil
	}
	v := &slowView{Rate: facts.Rate, Platform: platform, Why: facts.Rate.CaptureWhy}
	if facts.Rate.CaptureEvery > 0 && v.Why != "" {
		v.Every = core.Every(facts.Rate.CaptureEvery)
	}
	if waiting {
		v.Until, v.In = clockOf(facts.Rate.Until), waitWords(facts.Rate.Until.Sub(now))
		if hint, ok := capabilityOf(facts.Capabilities, "slow_down"); ok {
			v.Hint = &hint
		}
	}
	return v
}

// status is the workspace's state for Home, from the probe, its problems
// and its facts: the status word, the slow-down line, the capability
// report and the quiet line.
func (a *App) status(running *app.Running, p probeState, cards []problemCard, facts pluginapi.WorkspaceFacts) status {
	s := a.statusWord(running, p, cards)
	for _, c := range facts.Capabilities {
		// While the plan is not known the quiet line says so once; the line
		// about the automation steps would only repeat it.
		if c.Key == "builder_steps" && facts.Plan.State != pluginapi.PlanFree && facts.Plan.State != pluginapi.PlanPaid {
			continue
		}
		s.Works = append(s.Works, c)
	}
	if c, ok := capabilityOf(facts.Capabilities, "plan", pluginapi.CapabilityUnknown); ok && c.Why != "" {
		s.Quiet = &c
	}
	s.Slow = slowdown(facts, running.Entry.Plugin.Manifest().Name, hostNow())
	if s.Slow != nil && s.Slow.Until != nil && (s.Kind == "ok" || s.Kind == "attention") {
		s.Word, s.Kind, s.Until = "Slowed down by "+s.Slow.Platform+" · continues", "paused", s.Slow.Until
		s.Instant, s.InstantLabel = "", ""
	}
	return s
}

func (a *App) statusWord(running *app.Running, p probeState, cards []problemCard) status {
	health := running.Runtime.Health()
	switch {
	case running.Paused || running.Suspended:
		return status{Word: "Paused", Kind: "paused"}
	case p.done && p.health.Rejected || health.State == "failed" || health.State == "quarantined" || health.State == "stopped":
		return status{Word: "Not connected", Kind: "off"}
	case running.Entry.Workspace.Workflow.SaveOff:
		// Every step is off: nothing is saved until Save is turned on.
		return status{Word: "Paused · every step is off", Kind: "paused"}
	case hard(cards):
		return status{Word: "Needs attention", Kind: "attention"}
	case health.Realtime:
		return status{Word: "Working · instant", Kind: "ok"}
	}
	s := status{Word: "Working · checks every " + core.Every(running.Entry.Workspace.PollInterval), Kind: "ok"}
	for _, l := range a.upgradeLinks(running) {
		// The token goes into the same paste box as setup.
		s.Instant, s.InstantLabel = strings.Replace(l.URL, "/settings/upgrade?", "/settings/connect?", 1), l.Label
		break
	}
	return s
}
