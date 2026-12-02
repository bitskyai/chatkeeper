package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The Workflow page is the whole configuration of a workspace
// (docs/design/v2-non-technical.md §2.3): one read-only sentence that says
// what is saved now, and below it the editor, laid out as one card that
// starts the workflow and the steps that follow it:
//
//	⚡ Starts when   someone reacts with [🗄️ ▾] · who [you ▾] · where [all channels ▾]
//	1  Save the thread         [on]
//	2  Make a thread file      [on]  [Markdown ▾]
//	3  Mark it                 when saved [📥 ▾] · while it waits [⏳ ▾]
//	4  Delete it               [on]  after [1 minute ▾]
//
// The steps are fixed and in a fixed order: saving comes before deleting.
// Each step has its own switch. Steps 2 to 4 work from the saved copy, so
// they need step 1 on: turning Save off turns them off, and then the
// sentence says the workflow does nothing and Home shows it as paused.
// Every control saves as soon as it changes, through the validated config
// writer, so the sentence always says what is in effect. Turning delete on
// always shows the consent first. "Anyone" saves only; deleting stays with
// the installer and the people they chose. Configurations the editor cannot
// express keep working and are listed read-only, with "Use recommended
// settings".

// ruleMinutes are the undo windows the sentence offers.
var ruleMinutes = []int{0, 1, 10, 60, 1440}

// sentenceView is the rule as words, shared by the dashboard and Rules.
type sentenceView struct {
	Who, Verb, Emoji, Channels, Folder, Delay, Platform string
	// Delete is true while anything deletes; Older when only settings the
	// sentence cannot say (a batch schedule, platform steps) do.
	Delete, Older, Anyone bool
	// Nothing: the Save step is off, and with it every step.
	Nothing bool
	// Marks is the emoji a saved thread gets, when that step is on. Only
	// the Workflow page says it.
	Marks string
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
	Builder              bool
	AccessNote, TokenURL string
	SaveFile             bool
	// Save is the Save step's switch; the other steps need it on.
	Save                     bool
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

	// Mode is editorPage or editorSetup.
	Mode string
	// Paused: the workspace is not watching for reactions now.
	Paused bool
	// The two status emoji by name, and what each may be changed to.
	NotifyName, MarkerName       string
	NotifyChoices, MarkerChoices []ruleChoice
	// Format is the thread file's format; Formats are the ones offered.
	Format  string
	Formats []ruleChoice
	// Pickers: the shared emoji and people pickers are built, so they are
	// placed instead of the plain lists.
	Pickers bool
	// Owners are the chosen people, for the people picker.
	Owners []string
	// What each emoji must differ from, for the emoji picker.
	TriggerOthers, NotifyOthers, MarkerOthers []string
	// BuilderOff says why the platform's own automation steps cannot be
	// used here; nil when they can, or when nothing is known yet.
	BuilderOff *pluginapi.Capability
	// Setup holds what only setup screen 2 asks.
	Setup *setupEditor
}

// setupEditor is what setup screen 2 adds to the editor: the workspace is
// not saved yet, so it also asks its name and folder, and the person
// agrees to deleting on the way out.
type setupEditor struct {
	Name, Folder string
	// Level is what the pasted token can delete: all, own or none.
	Level string
}

// Editor is the view the workflow editor takes.
func (v *rulesView) Editor() workflowEditorView {
	return workflowEditorView{Mode: v.Mode, Consent: v.ConfirmOwners != "", Legacy: v.Legacy, Sentence: v.Sentence, rulesView: v}
}

// pickersBuilt reports whether the shared emoji and people pickers render
// anything yet. Until they do, the editor offers its own plain lists, so
// every emoji and person can be chosen either way.
var pickersBuilt = sync.OnceValue(func() bool {
	for _, name := range []string{"emoji-picker", "people-picker"} {
		t := pages.Lookup(name)
		if t == nil {
			return false
		}
		var b strings.Builder
		_ = t.Execute(&b, map[string]any{"Name": "reaction", "Value": "", "Values": []string{}, "Exclude": []string{}, "Workspace": ""})
		if strings.TrimSpace(b.String()) == "" {
			return false
		}
	}
	return true
})

// commonEmoji are offered first in the plain emoji lists.
var commonEmoji = []string{"file_cabinet", "inbox_tray", "hourglass_flowing_sand", "eyes", "white_check_mark", "bookmark", "pushpin", "star", "floppy_disk", "package", "label", "wastebasket"}

// fileFormats are the thread file formats, in the words the editor uses.
var fileFormats = []ruleChoice{{ID: pluginapi.FormatMarkdown, Label: "Markdown"}, {ID: pluginapi.FormatText, Label: "Plain text"}, {ID: pluginapi.FormatJSON, Label: "JSON"}}

// emojiChoices lists what an emoji field may be changed to: its value, the
// common ones, then the directory's, never one of taken.
func emojiChoices(value string, taken []string, reactions []pluginapi.Choice, more ...string) []ruleChoice {
	out, seen := []ruleChoice{}, map[string]bool{}
	glyphs := map[string]string{}
	for _, c := range reactions {
		if c.Glyph != "" {
			glyphs[c.ID] = c.Glyph
		}
	}
	add := func(id string, known bool) {
		if id == "" || seen[id] || slices.Contains(taken, id) || known && glyphs[id] == "" {
			return
		}
		seen[id] = true
		out = append(out, ruleChoice{ID: id, Label: ":" + id + ":", Glyph: emojiGlyph(id, reactions), Selected: id == value})
	}
	add(value, false)
	for _, id := range more {
		add(id, false)
	}
	for _, id := range commonEmoji {
		add(id, true)
	}
	for _, c := range reactions {
		if len(out) >= 48 {
			break
		}
		add(c.ID, true)
	}
	return out
}

// fillEmoji sets the three emoji fields of the editor.
func (v *rulesView) fillEmoji(trigger, notify, marker string, defaults pluginapi.InstallDefaults, reactions []pluginapi.Choice) {
	v.Emoji = trigger
	v.NotifyName, v.MarkerName = firstNonEmpty(notify, defaults.Notify), firstNonEmpty(marker, defaults.Marker)
	v.NotifyEmoji, v.MarkerEmoji = emojiGlyph(v.NotifyName, reactions), emojiGlyph(v.MarkerName, reactions)
	v.TriggerOthers = []string{v.NotifyName, v.MarkerName}
	v.NotifyOthers = []string{trigger, v.MarkerName}
	v.MarkerOthers = []string{trigger, v.NotifyName}
	v.Reactions = emojiChoices(trigger, v.TriggerOthers, reactions, defaults.Trigger)
	v.NotifyChoices = emojiChoices(v.NotifyName, v.NotifyOthers, reactions, defaults.Notify)
	v.MarkerChoices = emojiChoices(v.MarkerName, v.MarkerOthers, reactions, defaults.Marker)
	v.Pickers = pickersBuilt()
}

// fillFormats sets the thread file's format choices.
func (v *rulesView) fillFormats(format string) {
	v.Format = firstNonEmpty(format, pluginapi.FormatMarkdown)
	listed := false
	for _, f := range fileFormats {
		f.Selected = f.ID == v.Format
		listed = listed || f.Selected
		v.Formats = append(v.Formats, f)
	}
	if !listed {
		// A format the list does not name (set in the file) stays as it is.
		v.Formats = append(v.Formats, ruleChoice{ID: v.Format, Label: "As configured", Selected: true})
	}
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
	v := sentenceView{Nothing: ws.Workflow.SaveOff, Verb: "react", Folder: ws.Storage, Platform: platform, Delete: deletesAny(ws), Older: deletesAny(ws) && !deleteOn(ws), Delay: delayLabel(minutesOf(ws.Workflow.Delete.Undo))}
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

// back returns to the page the form was on: Home, Workflow or Activity.
// The form says which in its "from" field, filled in when the page was
// rendered, because every page asks the browser not to send Referer
// (Referrer-Policy: no-referrer); Referer is read only when a form has no
// such field. Whatever arrives, only its path is compared and only
// Activity's own filters are read from it: the address is always built
// here, so it is one of these three pages on this server.
func back(r *http.Request, workspace string) string {
	from := r.PostFormValue("from")
	if from == "" {
		from = r.Referer()
	}
	if u, e := url.Parse(from); e == nil && strings.HasPrefix(u.Path, "/workflow") {
		return "/workflow?" + url.Values{"workspace": {workspace}}.Encode()
	} else if e == nil && u.Path == "/activity" {
		// Activity keeps its filters; only they are read from the address.
		return readActivityFilter(u.Query()).url(nil) + "#workspace-" + workspace
	}
	return "/#workspace-" + workspace
}

// rules serves /workflow and its actions.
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
	case "/workflow/run", "/workflow/brake", "/workflow/waiting", "/workflow/join":
		if r.Method != "POST" {
			http.Redirect(w, r, "/workflow?"+url.Values{"workspace": {ws.ID}}.Encode(), http.StatusSeeOther)
			return
		}
		a.ruleAction(w, r, running)
		return
	case "/workflow", "/workflow/":
	default:
		http.NotFound(w, r)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	if r.Method == "GET" && r.Header.Get("HX-Request") == "true" {
		// The page asking for its Recent list again: only that is read, so
		// an open page asks the platform nothing.
		v := &rulesView{Workspace: ws.ID, CSRF: csrf, Platform: running.Entry.Plugin.Manifest().Name, Mode: editorPage, Recent: a.recentRows(ctx, running, 20)}
		a.render(w, page{Simple: true, Title: "Workflow", Kind: "rules", CSRF: csrf, Rules: v, Platform: v.Platform})
		return
	}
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
		v.Owners = nil
		for i := range v.People {
			v.People[i].Selected = slices.Contains(r.PostForm["owners"], v.People[i].ID)
			if v.People[i].Selected {
				v.Owners = append(v.Owners, v.People[i].ID)
			}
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
	a.render(w, page{Simple: true, Title: "Workflow", Kind: "rules", CSRF: csrf, Rules: v, Platform: v.Platform, ImageOrigins: emojiOrigins(v.Pickers, a.directory(ctx, ws.ID))})
}

func (a *App) rulesView(ctx context.Context, running *app.Running, csrf string) *rulesView {
	entry := running.Entry
	ws := entry.Workspace
	manifest := entry.Plugin.Manifest()
	dir := a.cachedDirectory(ctx, entry, directoryAge)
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
	trigger := ""
	if len(ws.Trigger.Reactions) > 0 {
		trigger = ws.Trigger.Reactions[0]
	}
	v.fillEmoji(trigger, ws.Workflow.Notify.Reaction, ws.Workflow.Delete.Marker, manifest.Defaults, dir.reactions)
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
	v.Save = !wf.SaveOff
	v.SaveFile, v.SaveFolder, v.ExportDir = wf.SaveFile.Enabled, wf.SaveFile.Folder, a.exportDir(ws)
	v.Notify = wf.Notify.Enabled
	v.Marker = wf.Delete.Marker != ""
	v.fillFormats(wf.SaveFile.Format)
	if v.Notify && v.Save {
		v.Sentence.Marks = v.NotifyEmoji
	}
	v.Mode, v.Paused = editorPage, running.Paused
	for _, c := range v.People {
		if c.Selected {
			v.Owners = append(v.Owners, c.ID)
		}
	}
	for _, c := range a.directory(ctx, ws.ID).Capabilities {
		if c.Key == "builder_steps" && c.State == "unavailable" {
			v.BuilderOff = &c
		}
	}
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

// emojiOrigins is where the shared emoji picker's custom emoji images come
// from, for the page's image policy; nothing while the picker is not placed.
func emojiOrigins(pickers bool, facts pluginapi.WorkspaceFacts) string {
	if !pickers {
		return ""
	}
	choices := make([]pluginapi.Choice, 0, len(facts.Emoji))
	for _, e := range facts.Emoji {
		choices = append(choices, pluginapi.Choice{ID: e.Name, Image: e.Image})
	}
	return imageOrigins(choices)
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

// personLabel never shows an empty handle such as "Name (@)" nor a raw id:
// an unnamed member is "a member" (the id is the choice's tooltip).
func personLabel(label, id string) string {
	label = strings.TrimSpace(strings.ReplaceAll(label, "(@)", ""))
	if label == "" || label == "@" || label == id {
		return "a member"
	}
	return label
}
