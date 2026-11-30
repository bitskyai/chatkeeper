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
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The Rules page is the whole configuration of a workspace as one sentence
// with inline controls (docs/design/simple-setup.md §2.2):
//
//	When [you ▾] react with [🗄️ ▾] in [all channels ChatKeeper is in ▾],
//	ChatKeeper saves the whole thread to <folder> and deletes it from the
//	platform after [1 minute ▾]. [Delete ● on]
//
// Every control saves as soon as it changes, through the validated config
// writer. Turning delete on always shows the consent first. "Anyone" saves
// only; deleting stays with the installer and the people they chose.
// Configurations the sentence cannot express keep working and are listed
// read-only under More options, with "Use recommended settings".

// ruleMinutes are the undo windows the sentence offers.
var ruleMinutes = []int{0, 1, 10, 60, 1440}

// sentenceView is the rule as words, shared by the dashboard and Rules.
type sentenceView struct {
	Who, Verb, Emoji, Channels, Folder, Delay, Platform string
	// Delete is true while anything deletes; Older when only settings the
	// sentence cannot say (a batch schedule, platform steps) do.
	Delete, Older, Anyone bool
}

type ruleChoice struct {
	ID, Label, Glyph  string
	Selected, Member  bool
	Joinable, Private bool
}

type rulesView struct {
	Workspace, CSRF, Platform string
	Sentence                  sentenceView
	WhoMode, Installer        string
	People                    []ruleChoice
	OwnerNotes                []string
	ConfirmOwners             string
	Emoji                     string
	Reactions                 []ruleChoice
	ChannelMode               string
	Channels                  []ruleChoice
	Minutes                   string
	Delete, CanDelete         bool
	// Builder: steps run from the platform's automation tool, so Delete
	// turns its delete step on or off.
	Builder                  bool
	AccessNote, TokenURL     string
	SaveFile                 bool
	SaveFolder, ExportDir    string
	Notify, Marker           bool
	NotifyEmoji, MarkerEmoji string
	Legacy                   []string
	Recent                   []recentRow
	Error, Notice            string
	Join                     *ruleChoice
	// Problems are the live connection's, the same lines Home shows.
	Problems []problemCard
	Open     string
	Managed  bool
	Others   []string
	// Self is the archive owner shown as "you" while the token's owner is
	// unknown; the form keeps them among the owners.
	Self string
}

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

func emojiGlyph(name string, choices []pluginapi.Choice) string {
	for _, c := range choices {
		if c.ID == name && c.Glyph != "" {
			return c.Glyph
		}
	}
	return simpleTemplateFuncs()["emoji"].(func(string) string)(name)
}

func minutesOf(d time.Duration) string { return strconv.FormatFloat(d.Minutes(), 'f', -1, 64) }

// sentence describes the workspace's rule in words.
func (a *App) sentence(running *app.Running, dir ruleDirectory, access pluginapi.DeleteAccess) sentenceView {
	ws := running.Entry.Workspace
	platform := running.Entry.Plugin.Manifest().Name
	names := map[string]string{}
	for _, p := range dir.people {
		names[p.ID] = personLabel(p.Label, p.ID)
	}
	installer, inferred := shownInstaller(ws, access)
	if n := personLabel(access.Name, installer); n != "a member" && !inferred {
		names[installer] = n
	}
	v := sentenceView{Verb: "react", Folder: ws.Storage, Platform: platform, Delete: deletesAny(ws), Older: deletesAny(ws) && !deleteOn(ws), Delay: delayLabel(minutesOf(ws.Workflow.Delete.Undo))}
	switch {
	case ws.Trigger.Who != "owner":
		v.Who, v.Verb, v.Anyone = "anyone", "reacts", true
	default:
		v.Who = "you"
		if n := names[installer]; n != "" && n != "a member" && !inferred {
			v.Who = "you (" + n + ")"
		}
		others := []string{}
		for _, id := range ws.Trigger.Owners {
			if id != installer {
				n := names[id]
				if n == "" {
					n = "a member"
				}
				others = append(others, n)
			}
		}
		if len(others) > 0 {
			v.Who = "you and " + strings.Join(others, ", ")
		}
	}
	emojis := []string{}
	for _, r := range ws.Trigger.Reactions {
		emojis = append(emojis, emojiGlyph(r, dir.reactions))
	}
	sep := " or "
	if !core.MatchAny(ws.Trigger) {
		sep = " and "
	}
	v.Emoji = strings.Join(emojis, sep)
	if ws.AutoChannels {
		v.Channels = "all channels ChatKeeper is in"
	} else {
		labels := map[string]string{}
		for _, c := range dir.channels {
			labels[c.ID] = strings.SplitN(c.Label, " ", 2)[0]
		}
		list := []string{}
		for _, id := range ws.Channels {
			l := channelLabel(running, id)
			if l == "a channel" && strings.HasPrefix(labels[id], "#") {
				l = labels[id]
			}
			list = append(list, l)
		}
		v.Channels = strings.Join(list, ", ")
		if v.Channels == "" {
			v.Channels = "no channels"
		}
	}
	return v
}

var legacyNames = map[string]string{"wastebasket": "🗑️", "white_check_mark": "✅"}

// legacySettings lists what a configuration sets that the sentence cannot
// say, in words, for More options.
func legacySettings(ws pluginapi.Workspace) []string {
	out := []string{}
	if !ws.Builtin() {
		out = append(out, "Steps run from the platform's own automation tool (see Settings > Integrations).")
	}
	if len(ws.Trigger.Reactions) > 1 {
		out = append(out, "Several reactions save a thread ("+colonList(ws.Trigger.Reactions)+").")
	}
	if !ws.Cleanup.Enabled {
		return out
	}
	ap := ws.CleanupApproval()
	if len(ap.Reactions) > 0 && !slices.Equal(ap.Reactions, ws.Trigger.Reactions) {
		out = append(out, "A separate reaction deletes a thread ("+colonList(ap.Reactions)+").")
	}
	if ws.Cleanup.MinAge > 0 {
		out = append(out, "Threads wait "+core.Plural(int(ws.Cleanup.MinAge.Round(time.Hour)/time.Hour), "hour", "hours")+" before they can be deleted.")
	}
	if ws.Cleanup.Scope == "messages" {
		out = append(out, "Single messages are deleted instead of whole threads.")
	}
	if ws.Cleanup.Every > 0 {
		out = append(out, "A batch delete runs every "+core.Every(ws.Cleanup.Every)+".")
	}
	return out
}

// legacySummary is the short form for the dashboard's problem card.
func legacySummary(ws pluginapi.Workspace) string {
	parts := []string{}
	ap := ws.CleanupApproval()
	if len(ap.Reactions) > 0 && !slices.Equal(ap.Reactions, ws.Trigger.Reactions) {
		glyph := legacyNames[ap.Reactions[0]]
		if glyph == "" {
			glyph = ":" + ap.Reactions[0] + ":"
		}
		parts = append(parts, "separate "+glyph+" reaction")
	}
	if ws.Cleanup.MinAge > 0 {
		parts = append(parts, strconv.Itoa(int(ws.Cleanup.MinAge.Round(time.Hour)/time.Hour))+"-hour wait")
	}
	if ws.Cleanup.Every > 0 {
		parts = append(parts, "batch deletes")
	}
	if ws.Cleanup.Scope == "messages" {
		parts = append(parts, "single messages")
	}
	if len(parts) == 0 {
		parts = append(parts, "settings the rule cannot show")
	}
	return strings.Join(parts, ", ")
}

func (a *App) pickWorkspace(w http.ResponseWriter, r *http.Request) *app.Running {
	id := r.FormValue("workspace")
	list := a.Manager.List()
	if id == "" && len(list) > 0 {
		sort.Slice(list, func(i, j int) bool { return list[i].Entry.Workspace.ID < list[j].Entry.Workspace.ID })
		id = list[0].Entry.Workspace.ID
	}
	running := a.running(id)
	if running == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
	return running
}

// back returns to the page the form was on: the dashboard or Rules.
func back(r *http.Request, workspace string) string {
	if u, e := url.Parse(r.Referer()); e == nil && strings.HasPrefix(u.Path, "/rules") {
		return "/rules?" + url.Values{"workspace": {workspace}}.Encode()
	}
	return "/#workspace-" + workspace
}

// rules serves /rules and its actions.
func (a *App) rules(w http.ResponseWriter, r *http.Request, csrf string) {
	if r.Method != "GET" && r.Method != "HEAD" && r.Method != "POST" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	running := a.pickWorkspace(w, r)
	if running == nil {
		return
	}
	ws := running.Entry.Workspace
	switch r.URL.Path {
	case "/rules/run", "/rules/brake", "/rules/join":
		if r.Method != "POST" {
			http.Redirect(w, r, "/rules?"+url.Values{"workspace": {ws.ID}}.Encode(), http.StatusSeeOther)
			return
		}
		a.ruleAction(w, r, running)
		return
	case "/rules", "/rules/":
	default:
		http.NotFound(w, r)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	notice, problem, confirm := "", "", ""
	if r.Method == "POST" {
		notice, problem, confirm = a.applyRule(ctx, ws.ID, r.PostForm)
		if updated := a.running(ws.ID); updated != nil {
			running = updated
		}
	}
	v := a.rulesView(ctx, running, csrf)
	v.Notice, v.Error = notice, problem
	if confirm != "" {
		// Show the choice waiting for its confirmation.
		v.ConfirmOwners, v.WhoMode = confirm, r.PostForm.Get("who")
		for i := range v.People {
			v.People[i].Selected = slices.Contains(r.PostForm["owners"], v.People[i].ID)
		}
		v.Open = "who"
	}
	if j := r.FormValue("join"); j != "" && r.Method == "GET" {
		for _, id := range running.Entry.Workspace.Channels {
			if id == j {
				c := ruleChoice{ID: id, Label: channelLabel(running, id)}
				for _, ch := range v.Channels {
					if ch.ID == id {
						c.Label, c.Private = ch.Label, ch.Private
					}
				}
				if c.Label == "a channel" {
					c.Label = "this channel"
				}
				v.Join = &c
			}
		}
	}
	if v.Open == "" {
		v.Open = r.FormValue("open")
	}
	a.render(w, page{Simple: true, Title: "Rules", Kind: "rules", CSRF: csrf, Rules: v, Platform: v.Platform})
}

func (a *App) rulesView(ctx context.Context, running *app.Running, csrf string) *rulesView {
	entry := running.Entry
	ws := entry.Workspace
	manifest := entry.Plugin.Manifest()
	dir := a.directory(ctx, entry, directoryAge)
	p := a.probe(running)
	v := &rulesView{Workspace: ws.ID, CSRF: csrf, Platform: manifest.Name, Managed: !config.Writable(a.opts.Config)}
	v.Sentence = a.sentence(running, dir, p.access)
	v.Problems = a.liveProblems(running)
	installer, inferred := shownInstaller(ws, p.access)
	v.Installer = "you"
	if inferred {
		// Not listed as another person, but still sent, so a save made
		// before the token's owner is known keeps them.
		v.Self = installer
	}
	deletes := deleters(ws)
	for _, person := range dir.people {
		if person.ID == installer {
			continue
		}
		c := ruleChoice{ID: person.ID, Label: personLabel(person.Label, person.ID), Selected: slices.Contains(ws.Trigger.Owners, person.ID)}
		v.People = append(v.People, c)
		if deletesAny(ws) && slices.Contains(deletes, person.ID) {
			v.OwnerNotes = append(v.OwnerNotes, c.Label)
		}
	}
	// Owners already configured stay listed even when the directory leaves
	// them out (a bot, a removed account), so a save keeps them until
	// someone unticks them.
	for _, id := range append(slices.Clone(ws.Trigger.Owners), deletes...) {
		if id == installer || slices.ContainsFunc(v.People, func(c ruleChoice) bool { return c.ID == id }) {
			continue
		}
		c := ruleChoice{ID: id, Label: id, Selected: slices.Contains(ws.Trigger.Owners, id)}
		if len(dir.people) > 0 {
			c.Label = id + " (not a person; untick to remove)"
		}
		v.People = append(v.People, c)
		if deletesAny(ws) && slices.Contains(deletes, id) {
			v.OwnerNotes = append(v.OwnerNotes, id)
		}
	}
	switch {
	case ws.Trigger.Who != "owner":
		v.WhoMode = "any"
	case len(ws.Trigger.Owners) > 1:
		v.WhoMode = "people"
	default:
		v.WhoMode = "owner"
	}
	if len(ws.Trigger.Reactions) > 0 {
		v.Emoji = ws.Trigger.Reactions[0]
	}
	seen := map[string]bool{}
	addReaction := func(c pluginapi.Choice) {
		if seen[c.ID] || c.ID == "" || c.ID == ws.Workflow.Notify.Reaction || c.ID == ws.Workflow.Delete.Marker {
			return
		}
		seen[c.ID] = true
		v.Reactions = append(v.Reactions, ruleChoice{ID: c.ID, Label: c.Label, Glyph: emojiGlyph(c.ID, dir.reactions), Selected: c.ID == v.Emoji})
	}
	addReaction(pluginapi.Choice{ID: v.Emoji})
	addReaction(pluginapi.Choice{ID: manifest.Defaults.Trigger})
	for _, c := range dir.reactions {
		if len(v.Reactions) >= 48 {
			break
		}
		if c.Glyph != "" {
			addReaction(c)
		}
	}
	v.ChannelMode = "pick"
	if ws.AutoChannels {
		v.ChannelMode = "auto"
	}
	listed := map[string]bool{}
	for _, c := range dir.channels {
		listed[c.ID] = true
		label := strings.SplitN(c.Label, " ", 2)[0]
		rc := ruleChoice{ID: c.ID, Label: label, Member: c.Group == "member", Private: c.Group == "private"}
		rc.Joinable = c.Group == "public"
		if ws.AutoChannels {
			rc.Selected = rc.Member
		} else {
			rc.Selected = slices.Contains(ws.Channels, c.ID)
		}
		v.Channels = append(v.Channels, rc)
	}
	for _, id := range ws.Channels {
		if !listed[id] {
			label := channelLabel(running, id)
			if label == "a channel" {
				label = "a private channel"
			}
			v.Channels = append(v.Channels, ruleChoice{ID: id, Label: label, Selected: true, Member: true})
		}
	}
	v.Minutes = minutesOf(ws.Workflow.Delete.Undo)
	if ws.Workflow.Delete.Undo == 0 && !ws.Workflow.Delete.Enabled {
		v.Minutes = "1"
	}
	v.Delete, v.Builder = deletesAny(ws), builderSteps(ws)
	v.TokenURL = connectURL(ws.ID)
	switch {
	case !p.done:
		v.CanDelete = p.hasToken || ws.Cleanup.TokenEnv != ""
	case p.access.Level == "own":
		v.CanDelete = true
		v.AccessNote = "You're not a " + manifest.Name + " admin, so " + manifest.Name + " only lets ChatKeeper delete your own messages. Threads with other people's messages are saved and stay in " + manifest.Name + "."
	case p.access.Level == "all":
		v.CanDelete = true
	}
	wf := ws.Workflow
	v.SaveFile, v.SaveFolder, v.ExportDir = wf.SaveFile.Enabled, wf.SaveFile.Folder, a.exportDir(ws)
	v.Notify = wf.Notify.Enabled
	v.NotifyEmoji = emojiGlyph(firstNonEmpty(wf.Notify.Reaction, manifest.Defaults.Notify), dir.reactions)
	v.Marker = wf.Delete.Marker != ""
	v.MarkerEmoji = emojiGlyph(firstNonEmpty(wf.Delete.Marker, manifest.Defaults.Marker), dir.reactions)
	v.Legacy = legacySettings(ws)
	v.Recent = a.recentRows(ctx, running, 20)
	for _, other := range a.Manager.List() {
		if other.Entry.Workspace.ID != ws.ID {
			v.Others = append(v.Others, other.Entry.Workspace.ID)
		}
	}
	sort.Strings(v.Others)
	return v
}

// builderSteps reports whether the workspace's steps run from the
// platform's automation tool instead of the rule.
func builderSteps(ws pluginapi.Workspace) bool { return !ws.Builtin() && ws.WorkflowSteps }

// personName is how the who control names a person.
func personName(people []pluginapi.Choice, id string) string {
	for _, p := range people {
		if p.ID == id {
			return personLabel(p.Label, id)
		}
	}
	return "a member"
}

// andList joins names as "Ana", "Ana and Cat", "Ana, Ben and Cat".
func andList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func mapIn(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	if v == nil {
		v = map[string]any{}
		m[key] = v
	}
	return v
}

var reactionName = regexp.MustCompile(`^[a-z0-9_+'-]{1,100}$`)

// applyRule saves one change of the sentence or More options. It returns a
// short notice on success, what to fix, or the sentence a person confirms
// before the people they chose can delete.
//
// Who may delete changes only through the who control (who_changed), and
// adding someone needs owners_consent; every other save keeps the delete
// owners exactly as they are.
func (a *App) applyRule(ctx context.Context, id string, f url.Values) (string, string, string) {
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
	if running != nil {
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
	dir := a.directory(ctx, *entry, -1)

	// Emoji.
	reactions := ws.Trigger.Reactions
	if emoji := strings.Trim(f.Get("reaction"), ":"); emoji != "" && (len(reactions) == 0 || emoji != reactions[0] || recommended) {
		if !reactionName.MatchString(emoji) {
			return "", "Choose an emoji from the list.", ""
		}
		if emoji == ws.Workflow.Notify.Reaction || emoji == ws.Workflow.Delete.Marker {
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
		owners = []string{}
		if installer != "" {
			owners = append(owners, installer)
		}
		if who != "owner" {
			owners = append(owners, picked...)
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

	// More options.
	if f.Get("options") == "1" {
		sf := mapIn(wf, "save_file")
		sf["enabled"] = f.Get("save_file") == "on"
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
		reaction, _ := nt["reaction"].(string)
		if reaction == "" && manifest.Defaults.Notify != "" && !slices.Contains(reactions, manifest.Defaults.Notify) {
			reaction = manifest.Defaults.Notify
			nt["reaction"] = reaction
		}
		nt["enabled"] = f.Get("notify") == "on" && (reaction != "" || nt["reply"] == true)
		if f.Get("marker") == "on" {
			marker := firstNonEmpty(ws.Workflow.Delete.Marker, manifest.Defaults.Marker)
			if marker != "" && !slices.Contains(reactions, marker) && marker != reaction {
				del["marker"] = marker
			}
		} else {
			delete(del, "marker")
		}
	}

	// Delete. Off stops every path that deletes: the built-in step, an
	// older batch schedule and the platform's automation steps all need
	// cleanup on. Pending deletes are then kept (builtinReconcile).
	turnOn := f.Get("delete") == "on" && !deletesAny(ws)
	// A workspace whose steps run from the platform's automation tool
	// stays that way: Delete on lets its delete step delete, each time
	// after the person confirms there. Nothing switches to the rule.
	builder := builderSteps(ws)
	switch {
	case f.Get("delete") == "off" && (deletesAny(ws) || ws.Workflow.Delete.Enabled):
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
		return "", "Saved, but ChatKeeper could not restart this workspace. Open Logs for details.", ""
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
	return "Saved.", "", ""
}

// ruleAction handles the per-thread, brake and join buttons.
func (a *App) ruleAction(w http.ResponseWriter, r *http.Request, running *app.Running) {
	ws := running.Entry.Workspace
	ctx := context.WithoutCancel(r.Context())
	var err error
	switch r.URL.Path {
	case "/rules/run":
		action := r.FormValue("action")
		if action != runKeep && action != runDeleteNow && action != runRetry {
			http.Error(w, "Choose a listed action.", http.StatusBadRequest)
			return
		}
		err = a.pendingDeleteAction(ctx, ws.ID, pluginapi.Key{Channel: r.FormValue("channel"), RootTS: r.FormValue("root")}, action)
	case "/rules/brake":
		decision := r.FormValue("action")
		if decision != brakeDelete && decision != brakeKeep {
			http.Error(w, "Choose a listed action.", http.StatusBadRequest)
			return
		}
		_, err = a.decideBrake(ctx, ws.ID, decision)
	case "/rules/join":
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
