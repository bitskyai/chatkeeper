package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/internal/logging"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Activity says what ChatKeeper did, in words (docs/design/v2-non-technical.md
// §2.5): one row per thread run, newest first and grouped by day, with its
// steps as plain lines; system events in words; problems first, each with
// its cause and one fix. Ids, step states and the raw log stay under the
// collapsed Technical log, which is also what Download for support exports.

// activityThreads is how many recent thread runs Activity reads.
const activityThreads = 100

// activityFilter is what the visitor asked Activity to show.
type activityFilter struct {
	Workspace string
	// Problems shows only rows that need a person.
	Problems bool
	// Waiting lists every thread waiting for the person's OK, from the
	// whole queue rather than the recent runs, a page at a time (Page,
	// from 1).
	Waiting bool
	Page    int
	// Since is "today", "week" or "" (any time).
	Since string
	// Query matches a thread's words, its channel or its lines.
	Query string
}

func readActivityFilter(q url.Values) activityFilter {
	f := activityFilter{Workspace: q.Get("workspace"), Problems: q.Get("show") == "problems", Waiting: q.Get("show") == "waiting", Query: strings.TrimSpace(q.Get("q"))}
	if f.Waiting {
		// The queue is listed whole: no other filter applies to it.
		f.Query = ""
		if n, e := strconv.Atoi(q.Get("page")); e == nil && n > 1 {
			f.Page = n
		}
		return f
	}
	switch q.Get("when") {
	case "today", "week":
		f.Since = q.Get("when")
	}
	return f
}

// url is Activity with this filter, changed by set.
func (f activityFilter) url(set func(*activityFilter)) string {
	if set != nil {
		set(&f)
	}
	v := url.Values{}
	if f.Workspace != "" {
		v.Set("workspace", f.Workspace)
	}
	if f.Problems {
		v.Set("show", "problems")
	}
	if f.Waiting {
		v.Set("show", "waiting")
		if f.Page > 1 {
			v.Set("page", strconv.Itoa(f.Page))
		}
	}
	if f.Since != "" {
		v.Set("when", f.Since)
	}
	if f.Query != "" {
		v.Set("q", f.Query)
	}
	if len(v) == 0 {
		return "/activity"
	}
	return "/activity?" + v.Encode()
}

// fields are the filter controls, in page.Fields: each a group of links
// (Value is the current one's URL) or the search box (Options carry the
// other filters as hidden inputs).
func (f activityFilter) fields(workspaces []string) []field {
	var out []field
	if len(workspaces) > 1 {
		ws := field{Name: "workspace", Title: "Workspace", Value: f.url(func(g *activityFilter) { g.Page = 0 })}
		ws.Options = append(ws.Options, pluginapi.Choice{ID: f.url(func(g *activityFilter) { g.Workspace, g.Page = "", 0 }), Label: "All workspaces"})
		for _, id := range workspaces {
			ws.Options = append(ws.Options, pluginapi.Choice{ID: f.url(func(g *activityFilter) { g.Workspace, g.Page = id, 0 }), Label: id})
		}
		out = append(out, ws)
	}
	out = append(out,
		field{Name: "show", Title: "Show", Value: f.url(func(g *activityFilter) { g.Page = 0 }), Options: []pluginapi.Choice{
			{ID: f.url(func(g *activityFilter) { g.Problems, g.Waiting, g.Page = false, false, 0 }), Label: "All"},
			{ID: f.url(func(g *activityFilter) { g.Problems, g.Waiting, g.Page = true, false, 0 }), Label: "Problems only"},
			{ID: f.url(func(g *activityFilter) { g.Problems, g.Waiting, g.Page = false, true, 0 }), Label: "Waiting for your OK"},
		}},
	)
	if f.Waiting {
		// The queue is listed whole, a page at a time: it has no other filters.
		return append(out, field{Name: "filtered"})
	}
	out = append(out,
		field{Name: "when", Title: "When", Value: f.url(nil), Options: []pluginapi.Choice{
			{ID: f.url(func(g *activityFilter) { g.Since = "today" }), Label: "Today"},
			{ID: f.url(func(g *activityFilter) { g.Since = "week" }), Label: "Last 7 days"},
			{ID: f.url(func(g *activityFilter) { g.Since = "" }), Label: "Any time"},
		}})
	search := field{Name: "q", Title: "Search threads and channels", Value: f.Query}
	if f.Workspace != "" {
		search.Options = append(search.Options, pluginapi.Choice{ID: "workspace", Label: f.Workspace})
	}
	if f.Problems {
		search.Options = append(search.Options, pluginapi.Choice{ID: "show", Label: "problems"})
	}
	if f.Since != "" {
		search.Options = append(search.Options, pluginapi.Choice{ID: "when", Label: f.Since})
	}
	out = append(out, search)
	if f.Problems || f.Since != "" || f.Query != "" {
		out = append(out, field{Name: "filtered"})
	}
	return out
}

// ActivityField is the filter control called name, for the template.
func (p page) ActivityField(name string) *field {
	for i := range p.Fields {
		if p.Fields[i].Name == name {
			return &p.Fields[i]
		}
	}
	return nil
}

// Filtered reports whether a feed filter other than the workspace is set,
// so an empty feed says "nothing matches" instead of "nothing yet".
func (p page) Filtered() bool { return p.ActivityField("filtered") != nil }

// Feed is the workspace's plain-language rows: day headings, thread runs
// and system events.
func (w workspaceRow) Feed() []activityRow {
	out := []activityRow{}
	for _, r := range w.Activity {
		if !r.Tech {
			out = append(out, r)
		}
	}
	return out
}

// Events is the workspace's technical event stream.
func (w workspaceRow) Events() []activityRow {
	out := []activityRow{}
	for _, r := range w.Activity {
		if r.Tech {
			out = append(out, r)
		}
	}
	return out
}

// NeedsYou is every feed row that needs a person, newest first, whatever
// the filters.
func (w workspaceRow) NeedsYou() []activityRow {
	out := []activityRow{}
	for _, r := range w.Activity {
		if r.Problem && r.Kind == "need" {
			out = append(out, r)
		}
	}
	return out
}

// logsPage is reachable only through the administrator session gate.
func (a *App) logsPage(w http.ResponseWriter, r *http.Request, csrf string) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	filter := q.Get("filter")
	if len(filter) > 200 || len(q.Get("q")) > 200 {
		http.Error(w, "Filter is too long", 400)
		return
	}
	limit := 200
	if q.Get("download") == "1" {
		limit = 100000
	}
	lines, e := logging.Tail(a.opts.Home, filter, limit)
	if e != nil {
		http.Error(w, "Cannot read logs", 500)
		return
	}
	// The loggers redact credentials as they write; reading redacts again,
	// so neither the page nor Download for support can show a token that
	// reached the file some other way. Reading never emits raw HTML.
	for i, line := range lines {
		lines[i] = redactLine(line)
	}
	w.Header().Set("Cache-Control", "no-store")
	if q.Get("download") == "1" {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="chatkeeper.log"`)
		fmt.Fprintln(w, strings.Join(lines, "\n"))
		return
	}
	f := readActivityFilter(q)
	pg := page{Title: "Activity", Kind: "logs", CSRF: csrf, Filter: filter, Text: strings.Join(lines, "\n")}
	if q.Get("lines") == "1" {
		// The log lines refresh themselves; they need nothing else.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = adminPages.ExecuteTemplate(w, "log-lines", pg)
		return
	}
	now := time.Now()
	var list []*app.Running
	if a.Manager != nil {
		pg.Error, list = a.Manager.Failure(), a.Manager.List()
	}
	ids := make([]string, 0, len(list))
	for _, running := range list {
		ids = append(ids, running.Entry.Workspace.ID)
	}
	sort.Strings(ids)
	if len(ids) < 2 || !containsString(ids, f.Workspace) {
		f.Workspace = ""
	}
	pg.Fields = f.fields(ids)
	// Row actions return here: this page with the filters it shows.
	from := f.url(nil)
	for _, running := range list {
		ws := running.Entry.Workspace
		if f.Workspace != "" && ws.ID != f.Workspace {
			continue
		}
		health := running.Runtime.Health()
		wr := workspaceRow{ID: ws.ID, Transport: transportLabel(running), CSRF: csrf, Platform: running.Entry.Plugin.Manifest().Name}
		if health.ErrorClass != "" {
			wr.Error = health.ErrorClass
			if health.LastError != "" {
				wr.Error += ": " + health.LastError
			}
		}
		// The same sentences and fixes as Home.
		wr.Problems = cardsFrom(from, a.problems(running, a.probe(running), csrf, a.requestDirectory(r, ws.ID).Capabilities))
		if f.Waiting {
			wr.Waiting = a.waitingQueue(r.Context(), running, csrf, f, now)
			wr.Waiting.Fix = fixesFrom(from, wr.Waiting.Fix)
			wr.Activity = wr.Waiting.Rows
		} else {
			wr.Activity = a.activityFeed(r.Context(), running, csrf, f, now)
		}
		for i := range wr.Activity {
			wr.Activity[i].Fix = fixesFrom(from, wr.Activity[i].Fix)
		}
		events := running.Runtime.Activity()
		if len(events) > 50 {
			events = events[:50]
		}
		wr.Activity = append(wr.Activity, activityRows(events, now)...)
		wr.Runs = a.recentRuns(r.Context(), running, 20)
		wr.Scheduled = a.scheduledRows(r.Context(), running)
		wr.Check = a.checkPanel(r.Context(), running)
		pg.Workspaces = append(pg.Workspaces, wr)
	}
	sort.Slice(pg.Workspaces, func(i, j int) bool { return pg.Workspaces[i].ID < pg.Workspaces[j].ID })
	a.render(w, pg)
}

// redactLine removes anything shaped like a credential from one log line.
// Each quoted part of the JSON line is redacted on its own, so the line
// keeps its shape.
var jsonLogString = regexp.MustCompile(`"(?:\\.|[^"\\])*"`)

func redactLine(line string) string {
	// Decode JSON strings before redacting so unicode and quote escapes
	// cannot hide credentials. Keep each record valid JSON.
	if json.Valid([]byte(line)) {
		return jsonLogString.ReplaceAllStringFunc(line, func(quoted string) string {
			var value string
			if json.Unmarshal([]byte(quoted), &value) != nil {
				return quoted
			}
			var safe bytes.Buffer
			encoder := json.NewEncoder(&safe)
			encoder.SetEscapeHTML(false)
			_ = encoder.Encode(redactLine(value))
			return strings.TrimSuffix(safe.String(), "\n")
		})
	}
	return pluginapi.Redact(line)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// activityFeed builds the workspace's feed: thread runs and system events
// that pass the filter, newest first, under day headings, followed by every
// problem row (Kind "need") for the Needs you list.
func (a *App) activityFeed(ctx context.Context, running *app.Running, csrf string, f activityFilter, now time.Time) []activityRow {
	platform := running.Entry.Plugin.Manifest().Name
	chips := map[pluginapi.Key]recentRow{}
	for _, row := range a.recentRows(ctx, running, activityThreads) {
		chips[pluginapi.Key{Channel: row.ChannelID, RootTS: row.Root}] = row
	}
	var rows []activityRow
	for _, it := range a.recentItems(ctx, running, activityThreads) {
		row, ok := chips[it.k]
		if !ok {
			continue
		}
		rows = append(rows, a.threadRun(ctx, running, it, row, csrf, now))
	}
	rows = append(rows, systemRows(platform, running.Runtime.Activity(), now)...)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].When.ISO > rows[j].When.ISO })
	var need []activityRow
	seen := map[string]bool{}
	for _, r := range rows {
		// A problem that repeats (the same error each round) needs you once.
		if r.Problem && !seen[r.Title+r.Channel+r.URL+r.Text] {
			seen[r.Title+r.Channel+r.URL+r.Text] = true
			n := r
			n.Kind, n.Open = "need", false
			need = append(need, n)
		}
	}
	out := []activityRow{}
	day := ""
	for _, r := range rows {
		if !f.keeps(r, now) {
			continue
		}
		t, _ := time.Parse(time.RFC3339, r.When.ISO)
		if d := dayLabel(t, now); d != day {
			day = d
			out = append(out, activityRow{Kind: "day", Text: d})
		}
		out = append(out, r)
	}
	return append(out, need...)
}

// waitingView is Activity's queue of threads waiting for the person's OK:
// every one of them, a page at a time, with Keep all for the whole queue.
type waitingView struct {
	Count, From, To int
	// Prev and Next are the neighbouring pages ("" at either end).
	Prev, Next string
	Fix        []fixAction
	Rows       []activityRow
}

// waitingQueue lists one page of the threads waiting for a person, newest
// first, each with Keep and Delete now. Keep all keeps the whole queue;
// Delete all answers for every one of them, through the brake.
func (a *App) waitingQueue(ctx context.Context, running *app.Running, csrf string, f activityFilter, now time.Time) *waitingView {
	ws := running.Entry.Workspace
	v := &waitingView{Count: a.waitingCount(ws.ID), Rows: []activityRow{}}
	if v.Count == 0 {
		return v
	}
	pages := (v.Count + waitingPageSize - 1) / waitingPageSize
	page := min(max(f.Page, 1), pages)
	keys, e := a.waitingKeys(ws.ID, (page-1)*waitingPageSize, waitingPageSize)
	if e != nil {
		return v
	}
	for _, it := range a.itemsFor(running, keys) {
		v.Rows = append(v.Rows, a.threadRun(ctx, running, it, a.recentRow(ctx, running, it, now), csrf, now))
	}
	v.From, v.To = (page-1)*waitingPageSize+1, (page-1)*waitingPageSize+len(v.Rows)
	at := func(n int) string {
		return f.url(func(g *activityFilter) { g.Page = n }) + "#workspace-" + ws.ID
	}
	if page > 1 {
		v.Prev = at(page - 1)
	}
	if page < pages {
		v.Next = at(page + 1)
	}
	v.Fix = []fixAction{
		{Label: "Keep all " + strconv.Itoa(v.Count) + " in " + running.Entry.Plugin.Manifest().Name, Post: "/workflow/waiting", Action: waitingKeep, Workspace: ws.ID, CSRF: csrf},
		{Label: "Delete all " + strconv.Itoa(v.Count), Post: "/workflow/waiting", Action: waitingDelete, Workspace: ws.ID, CSRF: csrf, Secondary: true},
	}
	return v
}

// keeps reports whether the filter shows row.
func (f activityFilter) keeps(r activityRow, now time.Time) bool {
	if f.Problems && !r.Problem {
		return false
	}
	t, e := time.Parse(time.RFC3339, r.When.ISO)
	if e != nil {
		return false
	}
	switch f.Since {
	case "today":
		if dayLabel(t, now) != "Today" {
			return false
		}
	case "week":
		if now.Sub(t) > 7*24*time.Hour {
			return false
		}
	}
	if f.Query == "" {
		return true
	}
	q := strings.ToLower(f.Query)
	hay := []string{r.Title, r.Channel, r.Text, r.Why}
	for _, c := range r.Chips {
		hay = append(hay, c.Text)
	}
	for _, l := range r.Lines {
		hay = append(hay, l.Text)
	}
	for _, s := range hay {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	return false
}

// dayLabel is "Today", "Yesterday", or the weekday and date.
func dayLabel(t, now time.Time) string {
	y1, m1, d1 := t.Local().Date()
	y2, m2, d2 := now.Local().Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return "Today"
	}
	if y, m, d := now.Local().AddDate(0, 0, -1).Date(); y1 == y && m1 == m && d1 == d {
		return "Yesterday"
	}
	if y1 == y2 {
		return t.Local().Format("Monday 2 January")
	}
	return t.Local().Format("Monday 2 January 2006")
}

// threadRun is one thread's row: its title, channel and chips as on Home,
// then each step that happened as one plain line, oldest first.
func (a *App) threadRun(ctx context.Context, running *app.Running, it *recentItem, rec recentRow, csrf string, now time.Time) activityRow {
	ws := running.Entry.Workspace
	platform := running.Entry.Plugin.Manifest().Name
	row := activityRow{Kind: "thread", Title: rec.Title, Channel: rec.Channel, URL: rec.URL, Chips: rec.Chips, When: at(it.at, now)}
	fix := func(f fixAction) []fixAction {
		f.Workspace, f.CSRF = ws.ID, csrf
		return []fixAction{f}
	}
	// File chips also carry the full path on Home; Activity omits it.
	for i := range row.Chips {
		if strings.HasPrefix(row.Chips[i].Text, "File") {
			row.Chips[i].Tip = ""
		}
	}
	info := a.rootInfo(ctx, running, it.k)
	saved := time.Time{}
	if running.Store != nil {
		saved, _ = running.Store.Modified(it.k)
	}
	var lines []activityLine
	add := func(t time.Time, text, tip string) {
		lines = append(lines, activityLine{When: at(t, now), Text: text, Tip: tip})
	}
	stepAt := func(s *stepState) time.Time {
		if s == nil || s.At == 0 {
			return time.Time{}
		}
		return time.Unix(s.At, 0)
	}
	if save := it.steps[stepSave]; !saved.IsZero() && save != nil && save.At > 0 && time.Unix(save.At, 0).Before(saved) {
		// The thread file is written after the copy; a later re-save
		// (a new reply) moves the copy's time, not when it was first saved.
		saved = time.Unix(save.At, 0)
	}
	add(saved, savedLine(info.messages, info.files), "Saved and checked in "+ws.Storage)
	if it.stepSaved != "" {
		add(saved, stepSavedLine(it.stepSaved), "")
	}
	if s := it.steps[stepSave]; s != nil {
		switch s.Status {
		case statusDone:
			// Keep the id-bearing path in the Technical log only.
			text := "Wrote the thread file"
			if ext := strings.TrimPrefix(filepath.Ext(s.Path), "."); ext != "" {
				text += " (" + ext + ")"
			}
			add(stepAt(s), text, "")
		case statusFailed:
			add(stepAt(s), "Couldn't write the thread file", s.Error)
			row.Problem, row.Why = true, "The thread is saved, but ChatKeeper couldn't write its thread file. Check that the folder can be written."
			row.Fix = fix(fixAction{Label: "Open Settings", URL: "/settings/#workspace-" + ws.ID})
		}
	}
	if s := it.steps[stepNotify]; s != nil && s.Status == statusDone {
		add(stepAt(s), "Marked it saved in "+platform, "")
	}
	// wait holds the choices of a thread still in its undo window.
	var wait []fixAction
	if rec.DeleteOff {
		add(time.Time{}, deleteOffText(platform), "")
	}
	if s := it.steps[stepDelete]; s != nil && ws.Builtin() {
		switch s.Status {
		case statusDone:
			text := "Checked the saved copy, then deleted it from " + platform
			if s.Deleted > 0 {
				text = "Checked the saved copy, then deleted " + pluralMessages(s.Deleted) + " from " + platform
			}
			add(stepAt(s), text, "")
		case statusScheduled:
			if s.Error == minAgeWait {
				add(stepAt(s), "Will delete it from "+platform+" after the older settings' wait", dueTip(s))
			} else {
				add(stepAt(s), "Will delete it from "+platform+" at "+time.Unix(s.Due, 0).Local().Format("3:04 PM")+" unless the reaction is removed", dueTip(s))
			}
			// Waiting in its undo window is not a problem, but the person
			// may decide now: keep it, or delete it at once.
			wait = append(wait, fix(fixAction{Label: "Keep in " + platform, Post: "/workflow/run", Action: runKeep, Channel: it.k.Channel, Root: it.k.RootTS, Secondary: true})...)
			wait = append(wait, fix(fixAction{Label: "Delete now", Post: "/workflow/run", Action: runDeleteNow, Channel: it.k.Channel, Root: it.k.RootTS, Secondary: true})...)
		case statusConfirm:
			row.Problem = true
			row.Why = "Waiting for you: ChatKeeper cannot tell whether this thread was marked before or after Delete was turned on, so it has not deleted it. Your saved copy is safe."
			row.Fix = fix(fixAction{Label: "Keep in " + platform, Post: "/workflow/run", Action: runKeep, Channel: it.k.Channel, Root: it.k.RootTS})
			row.Fix = append(row.Fix, fix(fixAction{Label: "Delete now", Post: "/workflow/run", Action: runDeleteNow, Channel: it.k.Channel, Root: it.k.RootTS})...)
			add(stepAt(s), row.Why, "")
		case statusHeld, statusWaiting:
			if s.Status == statusWaiting && !strings.Contains(s.Error, "delete-approval reaction") {
				if c := deleteChip(platform, s, now); c.State == "kept" {
					add(stepAt(s), c.Text, "")
				}
				break
			}
			row.Problem = true
			row.Why = "Waiting for a cleanup owner's delete approval. Add the approval reaction in " + platform + ", or keep the thread."
			row.Fix = fix(fixAction{Label: "Keep", Post: "/workflow/run", Action: runKeep, Channel: it.k.Channel, Root: it.k.RootTS})
			if s.Status == statusHeld {
				row.Why = "Waiting for your decision: too many threads were queued for deletion at once. Your saved copy is safe."
				row.Fix = append(row.Fix, fix(fixAction{Label: "Delete now", Post: "/workflow/run", Action: runDeleteNow, Channel: it.k.Channel, Root: it.k.RootTS})...)
			}
			add(stepAt(s), row.Why, "")
		case statusSkipped:
			why := keptWhy(s.Error)
			add(stepAt(s), "Kept in "+platform+": "+why, "")
			if admin := adminOnly(why); admin {
				row.Problem = true
				row.Why = "Kept in " + platform + ": it has messages from other people, and " + platform + " only lets admins delete those."
				row.Fix = fix(fixAction{Label: "Ask an admin", Copy: "Please make me a " + platform + " admin, or run ChatKeeper setup as an admin, so ChatKeeper can delete whole threads that I mark.", CopyID: "ask-admin-" + ws.ID + "-" + strings.NewReplacer(".", "-").Replace(it.k.Channel+"-"+it.k.RootTS)})
			}
		case statusFailed:
			if s.Final {
				add(stepAt(s), platform+" refused to delete it. Your saved copy is safe.", s.Error)
				row.Problem, row.Why = true, platform+" refused to delete it. Your saved copy is safe."
				row.Fix = fix(fixAction{Label: "Try again", Post: "/workflow/run", Action: runRetry, Channel: it.k.Channel, Root: it.k.RootTS})
			} else {
				text := "Couldn't delete it yet; trying again soon"
				if s.Due > 0 {
					text = "Couldn't delete it yet; trying again at " + time.Unix(s.Due, 0).Local().Format("3:04 PM")
				}
				add(stepAt(s), text, s.Error)
			}
		default:
			if c := deleteChip(platform, s, now); c.State == "kept" {
				add(stepAt(s), c.Text, "")
			}
		}
	}
	if o := it.sched; o != nil {
		if c, ok := scheduledChip(platform, o, scheduleOn(ws)); ok {
			add(o.at, strings.TrimSuffix(c.Text, " · by schedule")+" (by the delete schedule)", c.Tip)
			if c.State == "failed" && !row.Problem {
				row.Problem, row.Why = true, strings.TrimSuffix(c.Text, " · by schedule")
				row.Fix = fix(fixAction{Label: "See details", URL: "#scheduled-" + ws.ID})
			}
		}
	}
	// Lines without a time (an older run) take the run's own time.
	for i := range lines {
		if lines[i].When.IsZero() {
			lines[i].When = row.When
		}
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].When.ISO < lines[j].When.ISO })
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	row.Lines = lines
	// A schedule may have deleted the thread since (rec says so).
	if rec.CanDeleteNow {
		row.Fix = append(row.Fix, wait...)
	}
	// Problems and choices show without a click.
	row.Open = row.Problem || len(row.Fix) > 0
	return row
}

// savedLine is "Saved 5 messages and 1 file".
func savedLine(messages, files int) string {
	if messages == 0 {
		return "Saved the thread"
	}
	text := "Saved " + pluralMessages(messages)
	if files > 0 {
		text += " and " + core.Plural(files, "file", "files")
	}
	return text
}

// adminOnly reports whether a kept reason means only an admin could have
// deleted the thread.
func adminOnly(why string) bool {
	return why == "has messages from other people, which you can't delete" || why == "some messages can't be deleted with your access"
}

// systemRows turns runtime events, newest first, into feed rows. An error
// stops needing anyone once ChatKeeper has worked since: a later save,
// round or connection.
func systemRows(platform string, events []core.Activity, now time.Time) []activityRow {
	var rows []activityRow
	recovered := false
	for _, ev := range events {
		if row, ok := systemEvent(platform, ev, now); ok {
			if row.Problem && recovered {
				row.Problem, row.Check, row.Why = false, false, ""
			}
			rows = append(rows, row)
		}
		if ev.Kind == "archive" || ev.Kind == "poll" || ev.Kind == "realtime" && strings.HasPrefix(ev.Text, "Live events connected") {
			recovered = true
		}
	}
	return rows
}

var archiveFailed = regexp.MustCompile(`^Archive failed for a thread in (.+?) \([0-9.]+\)`)

// systemEvent turns a runtime event into words. Archives are already
// thread runs and polling rounds are not news; both stay in the technical
// log only.
func systemEvent(platform string, ev core.Activity, now time.Time) (activityRow, bool) {
	row := activityRow{Kind: "event", When: at(ev.At, now)}
	switch ev.Kind {
	case "realtime":
		if strings.HasPrefix(ev.Text, "Live events connected") {
			row.Icon, row.Text = "●", "Connected · instant"
		} else {
			row.Icon, row.Text = "⏸", "The instant connection dropped. ChatKeeper keeps checking on a timer until it is back."
		}
	case "check":
		row.Icon, row.Text = "✓", "Check now finished"
		if _, rest, ok := strings.Cut(ev.Text, ": "); ok {
			row.Text += ": " + rest
		}
	case "error":
		row.Icon, row.Problem, row.Check = "⚠", true, true
		switch m := archiveFailed.FindStringSubmatch(ev.Text); {
		case m != nil:
			row.Text = "Couldn't save a thread in " + m[1] + ". ChatKeeper will try again."
		case strings.HasPrefix(ev.Text, "Session failed"):
			row.Text = "ChatKeeper lost its connection to " + platform + ". It will try again."
		default:
			row.Text = "Something went wrong. ChatKeeper will try again."
		}
		row.Why = row.Text + " Check now shows what ChatKeeper sees in your channels."
	default:
		return row, false
	}
	return row, true
}
