package web

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/internal/export"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The workspace card follows the workflow pipeline (Trigger → Archive → Save
// thread file → Notify → Delete) and lists recent runs, one row per triggered
// thread. The raw event stream is kept under a collapsed technical log.

// pipelineStep is one step of the workflow summary.
type pipelineStep struct {
	Name, Summary string
	// Title is a tooltip with technical detail (channel ids).
	Title string
	On    bool
}

// runChip is one step's status in a recent run: done, waiting, skipped or
// failed, with the reason shown as a tooltip.
type runChip struct {
	Step, Status, Reason string
}

// runRow is one triggered thread.
type runRow struct {
	URL, Label string
	Title      string
	Channel    string
	Root       string
	Steps      []runChip
	When       when
	// Pending: the delete has not happened and can still be kept;
	// CanDeleteNow: it is in its undo window or paused by the brake.
	Pending, CanDeleteNow bool
	// Actions, when set, shows Keep and Delete now for a pending delete.
	Actions *runActions
}

// runActions is what a recent run's Keep and Delete now forms post.
type runActions struct {
	CSRF, Workspace, Platform string
}

// when is a time shown relatively ("2 min ago") with the exact local time as
// a tooltip and a machine-readable datetime for the browser to localize.
type when struct {
	Ago, Local, ISO string
}

func (w when) IsZero() bool { return w.ISO == "" }

// activityRow is one technical-log entry.
type activityRow struct {
	When       when
	Kind, Text string
}

func at(t, now time.Time) when {
	if t.IsZero() {
		return when{}
	}
	return when{Ago: ago(t, now), Local: t.Local().Format("Mon 2 Jan 2006, 15:04:05 MST"), ISO: t.UTC().Format(time.RFC3339)}
}

// ago renders t relative to now for people: "just now", "2 min ago",
// "3 hours ago", "yesterday", "5 days ago", then the date.
func ago(t, now time.Time) string {
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < 45*time.Second:
		return "just now"
	case d < 90*time.Second:
		return "1 min ago"
	case d < time.Hour:
		return strconv.Itoa(int((d+30*time.Second)/time.Minute)) + " min ago"
	case d < 90*time.Minute:
		return "1 hour ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int((d+30*time.Minute)/time.Hour)) + " hours ago"
	case d < 48*time.Hour:
		return "yesterday"
	case d < 7*24*time.Hour:
		return strconv.Itoa(int(d/(24*time.Hour))) + " days ago"
	}
	if t.Year() == now.Year() {
		return t.Local().Format("2 Jan")
	}
	return t.Local().Format("2 Jan 2006")
}

func colonList(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = ":" + n + ":"
	}
	return strings.Join(out, " ")
}

// channelLabel is "#name" from the running capture's cache, or "a channel"
// while the name is unknown. Asking queues a background name refresh; the id
// itself is only ever shown as a tooltip (see channelTitle).
func channelLabel(running *app.Running, id string) string {
	if running != nil && running.Runtime != nil {
		if n := running.Runtime.ChannelName(id); n != "" {
			return "#" + n
		}
	}
	return "a channel"
}

// channelTitle is the tooltip for a channel label: its id.
func channelTitle(id string) string {
	if id == "" {
		return ""
	}
	return "Channel id " + id
}

// threadTitle is the tooltip for a thread label: channel and thread ids.
func threadTitle(k pluginapi.Key) string {
	return "Channel id " + k.Channel + " · thread " + k.RootTS
}

// channelsSummary describes the trigger's channels by name.
func channelsSummary(running *app.Running) string {
	ws := running.Entry.Workspace
	if ws.AutoChannels {
		return "all channels the app is in"
	}
	names := []string{}
	for _, id := range ws.Channels {
		names = append(names, channelLabel(running, id))
	}
	if len(names) == 0 {
		return "no channels"
	}
	return strings.Join(names, ", ")
}

// channelIDs is the tooltip listing the trigger's channel ids.
func channelIDs(running *app.Running) string {
	ws := running.Entry.Workspace
	if ws.AutoChannels || len(ws.Channels) == 0 {
		return ""
	}
	return "Channel ids " + strings.Join(ws.Channels, ", ")
}

// pipeline summarizes the workspace's workflow steps.
func (a *App) pipeline(running *app.Running) []pipelineStep {
	ws := running.Entry.Workspace
	platform := running.Entry.Plugin.Manifest().Name
	who := "anyone"
	if ws.Trigger.Who == "owner" {
		who = "owners only"
	}
	match := ""
	if len(ws.Trigger.Reactions) > 1 {
		match = " (" + matchMode(ws.Trigger) + " of these)"
	}
	steps := []pipelineStep{
		{Name: "Trigger", On: true, Summary: colonList(ws.Trigger.Reactions) + match + " · " + who + " · " + channelsSummary(running), Title: channelIDs(running)},
		{Name: "Archive", On: true, Summary: "Always on · " + ws.Storage},
	}
	if !ws.Builtin() {
		return append(steps, pipelineStep{Name: "Workflow Builder steps", On: ws.WorkflowSteps, Summary: "Save, notify and delete run as steps in " + platform + " workflows"})
	}
	wf := ws.Workflow
	save := pipelineStep{Name: "Save thread file", On: wf.SaveFile.Enabled, Summary: "Off"}
	if wf.SaveFile.Enabled {
		save.Summary = "On · " + wf.SaveFile.Format + " → " + a.exportDir(ws)
		if wf.SaveFile.Folder != "" {
			save.Summary += "/" + wf.SaveFile.Folder
		}
	}
	notify := pipelineStep{Name: "Notify", On: wf.Notify.Enabled, Summary: "Off"}
	if wf.Notify.Enabled {
		parts := []string{}
		if wf.Notify.Reaction != "" {
			parts = append(parts, "react :"+wf.Notify.Reaction+":")
		}
		if wf.Notify.Reply {
			parts = append(parts, "reply in thread")
		}
		notify.Summary = "On · " + strings.Join(parts, " and ")
	}
	del := pipelineStep{Name: "Delete from " + platform, On: wf.Delete.Enabled, Summary: "Off"}
	if wf.Delete.Enabled {
		del.Summary = "On · undo window " + undoText(wf.Delete.Undo)
	}
	return append(steps, save, notify, del)
}

func undoText(d time.Duration) string {
	if d <= 0 {
		return "none (deletes right after approval)"
	}
	if d%time.Minute == 0 {
		return core.Plural(int(d/time.Minute), "minute", "minutes")
	}
	return core.Plural(int(d.Round(time.Second)/time.Second), "second", "seconds")
}

// labelCache keeps readable thread labels; reading a snapshot verifies every
// document, so the dashboard's refresh must not do it for every row.
type labelCache struct {
	mu sync.Mutex
	m  map[string]cachedLabel
}

type cachedLabel struct {
	text string
	at   time.Time
}

const labelTTL = 5 * time.Minute

// rootTitle is the first ~60 characters of the thread's first message.
func (a *App) rootTitle(ctx context.Context, running *app.Running, k pluginapi.Key) string {
	key := running.Entry.Workspace.ID + "\x00" + k.Channel + "\x00" + k.RootTS
	a.labels.mu.Lock()
	if c, ok := a.labels.m[key]; ok && time.Since(c.at) < labelTTL {
		a.labels.mu.Unlock()
		return c.text
	}
	a.labels.mu.Unlock()
	title := ""
	if running.Store != nil {
		if snap, e := running.Store.Read(ctx, k); e == nil && snap != nil && len(snap.Messages) > 0 {
			if text, e := running.Entry.Plugin.Content().Text(ctx, snap.Messages[0], snap.Users); e == nil {
				title = shortTitle(export.Title(text), 60)
			}
		}
	}
	a.labels.mu.Lock()
	if a.labels.m == nil || len(a.labels.m) > 2000 {
		a.labels.m = map[string]cachedLabel{}
	}
	a.labels.m[key] = cachedLabel{text: title, at: time.Now()}
	a.labels.mu.Unlock()
	return title
}

func shortTitle(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// postedAt reads a "seconds.fraction" message id as a time, if it is one.
func postedAt(ts string) time.Time {
	sec, _, _ := strings.Cut(ts, ".")
	n, e := strconv.ParseInt(sec, 10, 64)
	if e != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// threadLabel is "#channel · first words of the thread", falling back to
// when the thread was posted. Raw ids are never the whole label.
func (a *App) threadLabel(ctx context.Context, running *app.Running, k pluginapi.Key) string {
	ch := channelLabel(running, k.Channel)
	if title := a.rootTitle(ctx, running, k); title != "" {
		return ch + " · " + title
	}
	if t := postedAt(k.RootTS); !t.IsZero() {
		return ch + " · thread from " + t.Local().Format("2 Jan 2006 15:04")
	}
	return ch + " · thread " + k.RootTS
}

func viewURL(ws string, k pluginapi.Key) string {
	return "/view/" + ws + "/" + k.Channel + "/" + k.RootTS
}

// chip turns a stored step state into a status chip.
func chip(step string, enabled bool, s *stepState, now time.Time) runChip {
	c := runChip{Step: step}
	if s == nil {
		if enabled {
			return runChip{Step: step, Status: statusWaiting, Reason: "Waits for the steps before it"}
		}
		return runChip{Step: step, Status: statusSkipped, Reason: "Turned off in the workflow"}
	}
	c.Reason = s.Error
	switch s.Status {
	case statusDone:
		c.Status = statusDone
		if s.Path != "" {
			c.Reason = s.Path
		}
		if step == "Delete" && s.Deleted > 0 {
			c.Reason = core.Plural(s.Deleted, "message", "messages") + " deleted"
		}
	case statusFailed:
		c.Status = statusFailed
		if s.Due > 0 && !s.Final {
			c.Reason += " · retries at " + time.Unix(s.Due, 0).Local().Format("15:04")
		}
	case statusSkipped:
		c.Status = statusSkipped
	case statusScheduled:
		c.Status = statusWaiting
		if s.Due > 0 {
			c.Reason = "Deletes at " + time.Unix(s.Due, 0).Local().Format("15:04") + " unless the trigger reaction is removed"
		}
	default: // pending, waiting
		c.Status = statusWaiting
		if c.Reason == "" {
			c.Reason = "Waits for the steps before it"
		}
	}
	if c.Reason == "" {
		c.Reason = c.Status
	}
	return c
}

// recentRuns lists the workspace's most recently triggered threads with the
// status of each pipeline step. Built-in workflow runs come with their step
// states; other archived threads show Archive done and the rest as off.
func (a *App) recentRuns(ctx context.Context, running *app.Running, limit int) []runRow {
	ws := running.Entry.Workspace
	now := time.Now()
	type item struct {
		k     pluginapi.Key
		at    time.Time
		steps map[string]*stepState
	}
	items := map[pluginapi.Key]*item{}
	if ws.Builtin() {
		rows, e := a.db.Query("SELECT channel,root,state,updated FROM builtin_workflow_runs WHERE workspace=? ORDER BY updated DESC LIMIT ?", ws.ID, limit)
		if e == nil {
			for rows.Next() {
				var k pluginapi.Key
				var raw string
				var updated int64
				if rows.Scan(&k.Channel, &k.RootTS, &raw, &updated) != nil {
					continue
				}
				var st runState
				if json.Unmarshal([]byte(raw), &st) != nil {
					continue
				}
				items[k] = &item{k: k, at: time.Unix(updated, 0), steps: st.Steps}
			}
			_ = rows.Close()
		}
	}
	if running.Store != nil {
		if keys, e := running.Store.Keys(ctx); e == nil {
			for _, k := range keys {
				modified, _ := running.Store.Modified(k)
				if it := items[k]; it != nil {
					if modified.After(it.at) {
						it.at = modified
					}
					continue
				}
				if modified.IsZero() {
					modified = postedAt(k.RootTS)
				}
				items[k] = &item{k: k, at: modified}
			}
		}
	}
	list := make([]*item, 0, len(items))
	for _, it := range items {
		list = append(list, it)
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].at.Equal(list[j].at) {
			return list[i].at.After(list[j].at)
		}
		return list[i].k.RootTS > list[j].k.RootTS
	})
	if len(list) > limit {
		list = list[:limit]
	}
	platform := running.Entry.Plugin.Manifest().Name
	out := []runRow{}
	for _, it := range list {
		row := runRow{URL: viewURL(ws.ID, it.k), Label: a.threadLabel(ctx, running, it.k), Title: threadTitle(it.k), Channel: it.k.Channel, Root: it.k.RootTS, When: at(it.at, now)}
		row.Steps = append(row.Steps, runChip{Step: "Archive", Status: statusDone, Reason: "Saved and verified in " + ws.Storage})
		if ws.Builtin() {
			row.Steps = append(row.Steps,
				chip("Save", stepEnabled(ws, stepSave), it.steps[stepSave], now),
				chip("Notify", stepEnabled(ws, stepNotify), it.steps[stepNotify], now),
				chip("Delete", stepEnabled(ws, stepDelete), it.steps[stepDelete], now))
			if d := it.steps[stepDelete]; d != nil {
				row.Pending = d.Status == statusScheduled || d.Status == statusHeld || d.Status == statusFailed && !d.Final
				row.CanDeleteNow = d.Status == statusScheduled || d.Status == statusHeld
			}
		} else {
			row.Steps = append(row.Steps, runChip{Step: "Workflow steps", Status: statusSkipped, Reason: "Run by " + platform + " workflows; see Logs"})
		}
		out = append(out, row)
	}
	return out
}

func activityRows(list []core.Activity, now time.Time) []activityRow {
	out := make([]activityRow, 0, len(list))
	for _, a := range list {
		out = append(out, activityRow{When: at(a.At, now), Kind: a.Kind, Text: a.Text})
	}
	return out
}

// checkView is a Check now result prepared for display: readable thread
// labels, relative times and findings grouped by what they mean.
type checkView struct {
	Workspace         string
	Running           bool
	Started, Finished when
	Took              string
	Trigger           string
	Error             string
	Connection        string
	Channels          []channelCheckView
	Findings          []findingView
}

type channelCheckView struct {
	Label, Title      string
	Membership, Error string
	Summary           string
	Member            bool
	Scanned, Omitted  int
	Roots             []rootCheckView
}

type rootCheckView struct {
	Label, Title, URL, Reactions, Result string
}

type findingView struct {
	Kind, Title, Text string
	// Tip is a tooltip with the ids the finding is about.
	Tip string
}

var findingTitles = map[string]string{
	"problem": "Needs attention",
	"tip":     "Why a thread was not archived",
	"info":    "How capture works now",
}

// newCheckView prepares a report; running may be nil (setup wizard).
func (a *App) newCheckView(ctx context.Context, running *app.Running, r *core.CheckReport, pending bool, started time.Time) *checkView {
	now := time.Now()
	v := &checkView{Running: pending, Started: at(started, now)}
	if r == nil {
		return v
	}
	v.Workspace, v.Error = r.Workspace, r.Error
	if !r.Started.IsZero() {
		v.Started = at(r.Started, now)
	}
	if !r.Finished.IsZero() {
		v.Finished = at(r.Finished, now)
		v.Took = "under a second"
		if secs := int(r.Finished.Sub(r.Started).Round(time.Second) / time.Second); secs > 0 {
			v.Took = core.Plural(secs, "second", "seconds")
		}
	}
	match := "any"
	if !core.MatchAny(r.Trigger) {
		match = "all"
	}
	v.Trigger = colonList(r.Trigger.Reactions) + " (" + match + ")"
	switch {
	case !r.Realtime:
		v.Connection = "Live events off · polling every " + core.Every(r.Interval) + " (first-message reactions only)"
	case r.RealtimeConnected:
		v.Connection = "Live events connected · backup check every " + core.Every(r.Interval)
	default:
		v.Connection = "Live events not connected · backup check every " + core.Every(r.Interval)
	}
	for _, ch := range r.Channels {
		cv := channelCheckView{Title: channelTitle(ch.ID), Error: ch.Error, Scanned: ch.Scanned, Omitted: ch.Omitted, Member: ch.Member}
		if ch.Name != "" {
			cv.Label = "#" + ch.Name
		} else {
			cv.Label = channelLabel(running, ch.ID)
		}
		switch {
		case !ch.MemberKnown:
			cv.Membership, cv.Member = "membership unknown", true
		case ch.Member:
			cv.Membership = "app is a member"
		default:
			cv.Membership = "app is NOT a member: invite it"
		}
		cv.Summary = cv.Membership + " · " + core.Plural(ch.Scanned, "thread", "threads") + " scanned · " + core.Plural(len(ch.Roots)+ch.Omitted, "with reactions", "with reactions")
		for _, root := range ch.Roots {
			k := pluginapi.Key{Channel: ch.ID, RootTS: root.RootTS}
			rv := rootCheckView{Title: threadTitle(k), Reactions: strings.Join(root.Reactions, " "), Result: root.Result}
			if running != nil {
				rv.Label = a.threadLabel(ctx, running, k)
				if strings.HasPrefix(root.Result, "archived") || strings.HasPrefix(root.Result, "already archived") {
					rv.URL = viewURL(running.Entry.Workspace.ID, k)
				}
			} else if t := postedAt(root.RootTS); !t.IsZero() {
				rv.Label = "thread from " + t.Local().Format("2 Jan 2006 15:04")
			} else {
				rv.Label = "a thread"
			}
			cv.Roots = append(cv.Roots, rv)
		}
		v.Channels = append(v.Channels, cv)
	}
	findings := r.Findings
	if len(findings) == 0 {
		for _, h := range r.Hints {
			findings = append(findings, core.Finding{Kind: "problem", Text: h})
		}
	}
	for _, f := range findings {
		if f.Text == r.Error && r.Error != "" {
			continue // shown as the error line
		}
		fv := findingView{Kind: f.Kind, Title: findingTitles[f.Kind], Text: f.Text}
		switch {
		case f.RootTS != "":
			fv.Tip = threadTitle(pluginapi.Key{Channel: f.Channel, RootTS: f.RootTS})
		case f.Channel != "":
			fv.Tip = channelTitle(f.Channel)
		}
		v.Findings = append(v.Findings, fv)
	}
	return v
}

// checkState tracks a running or finished Check now per workspace.
type checkState struct {
	running bool
	started time.Time
	report  *core.CheckReport
}
