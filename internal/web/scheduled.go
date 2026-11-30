package web

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/cleanup"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A workspace whose configuration file sets a batch schedule (cleanup
// every_hours) deletes without the built-in Delete step, so its results are
// not in the step states Recent reads. They are in cleanup_runs, marked
// source='schedule'. This file turns those runs into the same words: one
// chip per thread on Recent, a dashboard problem when the last run failed,
// and every run with its reasons on Logs.

const sourceSchedule = "schedule"

// scheduledWindow is how many scheduled runs Recent and Logs look back.
const scheduledWindow = 10

// Outcomes of one thread in a scheduled run.
const (
	schedDeleted = "deleted"
	// schedCleaned: an earlier delete, by any path, already removed it.
	schedCleaned = "cleaned"
	schedWaiting = "waiting"
	schedKept    = "kept"
	schedFailed  = "failed"
	// schedUnmarked: nobody asked for this thread to be deleted.
	schedUnmarked = "unmarked"
)

type scheduledRun struct {
	id     int64
	at     time.Time
	status string
	report cleanup.Report
}

// scheduledOutcome is the latest scheduled result of one thread.
type scheduledOutcome struct {
	kind, reason string
	deleted      int
	// at is when the thread first got this result, so a thread kept or
	// failing run after run does not move up Recent each time.
	at time.Time
}

type scheduledCache struct {
	id      int64
	status  string
	runs    []scheduledRun
	threads map[pluginapi.Key]*scheduledOutcome
}

// scheduleOn reports whether a batch schedule deletes for the workspace.
func scheduleOn(ws pluginapi.Workspace) bool { return ws.Cleanup.Enabled && ws.Cleanup.Every > 0 }

// markScheduled records that run id was started by the schedule.
func (a *App) markScheduled(id int64) {
	_, _ = a.db.Exec("UPDATE cleanup_runs SET source=? WHERE id=?", sourceSchedule, id)
}

// scheduledKind sorts a thread's cleanup status into an outcome.
func scheduledKind(t cleanup.Thread) string {
	switch t.Status {
	case "deleted":
		return schedDeleted
	case "cleaned":
		return schedCleaned
	case "deferred", "rate-limited":
		return schedWaiting
	case "kept":
		return schedKept
	case "dry-run":
		return schedUnmarked
	case "blocked":
		if strings.Contains(t.Reason, "owner trigger missing") || strings.Contains(t.Reason, "no individually approved messages") || strings.Contains(t.Reason, "preview changed") {
			return schedUnmarked
		}
	}
	return schedFailed
}

// scheduled returns the workspace's last scheduled runs, newest first, and
// the latest outcome of every thread in them.
func (a *App) scheduled(ws string) ([]scheduledRun, map[pluginapi.Key]*scheduledOutcome) {
	var id int64
	var status string
	if a.db.QueryRow("SELECT id,status FROM cleanup_runs WHERE workspace=? AND source=? ORDER BY id DESC LIMIT 1", ws, sourceSchedule).Scan(&id, &status) != nil {
		return nil, nil
	}
	a.schedMu.Lock()
	c := a.schedCache[ws]
	a.schedMu.Unlock()
	// A running run's report grows; everything else is final.
	if c != nil && c.id == id && c.status == status && status != "running" {
		return c.runs, c.threads
	}
	rows, e := a.db.Query("SELECT id,at,status,report FROM cleanup_runs WHERE workspace=? AND source=? ORDER BY id DESC LIMIT ?", ws, sourceSchedule, scheduledWindow)
	if e != nil {
		return nil, nil
	}
	runs := []scheduledRun{}
	for rows.Next() {
		var r scheduledRun
		var at int64
		var raw string
		if rows.Scan(&r.id, &at, &r.status, &raw) != nil {
			continue
		}
		_ = json.Unmarshal([]byte(raw), &r.report)
		r.at = time.Unix(at, 0)
		runs = append(runs, r)
	}
	_ = rows.Close()
	threads := map[pluginapi.Key]*scheduledOutcome{}
	settled := map[pluginapi.Key]bool{}
	for _, r := range runs {
		for _, t := range r.report.Threads {
			k := pluginapi.Key{Channel: t.Channel, RootTS: t.RootTS}
			kind := scheduledKind(t)
			o := threads[k]
			switch {
			case o == nil:
				threads[k] = &scheduledOutcome{kind: kind, reason: t.Reason, deleted: deletedCount(t), at: r.at}
			case settled[k]:
			case o.kind == schedCleaned && kind == schedDeleted:
				// The run that deleted it says how much and when.
				o.kind, o.deleted, o.at = schedDeleted, deletedCount(t), r.at
				settled[k] = true
			case o.kind == kind && kind != schedDeleted:
				o.at = r.at
			case o.kind != schedCleaned:
				settled[k] = true
			}
		}
	}
	a.schedMu.Lock()
	if a.schedCache == nil {
		a.schedCache = map[string]*scheduledCache{}
	}
	a.schedCache[ws] = &scheduledCache{id: id, status: status, runs: runs, threads: threads}
	a.schedMu.Unlock()
	return runs, threads
}

// scheduledWhy says in words why a scheduled delete failed.
func scheduledWhy(platform, status, reason string) string {
	switch {
	case status == "partial":
		return "only some of its messages were deleted"
	case status == "unknown/pending":
		return "a delete did not finish"
	case status == "refused" || strings.Contains(reason, "refused"):
		return platform + " refused"
	case strings.Contains(reason, "archive incomplete"):
		return "its saved copy is incomplete"
	case strings.Contains(reason, "integrity"):
		return "its saved copy could not be checked"
	case strings.Contains(reason, "boundary"):
		return "it is outside this workspace's channels"
	case strings.Contains(reason, "no cleanup owners") || strings.Contains(reason, "no delete approval reaction"):
		return "nobody is set as allowed to delete"
	}
	return "it could not be deleted"
}

// scheduledChip is the Deleted chip of a thread the schedule handled. on is
// false once the schedule stopped: only what it did then still shows.
func scheduledChip(platform string, o *scheduledOutcome, on bool) (recentChip, bool) {
	switch o.kind {
	case schedDeleted:
		text := "Deleted ✓"
		if o.deleted > 0 {
			text += " (" + pluralMessages(o.deleted) + ")"
		}
		return recentChip{Text: text + " · by schedule", State: "done"}, true
	case schedCleaned:
		return recentChip{Text: "Deleted ✓", State: "done"}, true
	case schedKept:
		return recentChip{Text: "Kept in " + platform + ": " + keptWhy(o.reason) + " · by schedule", State: "kept"}, true
	}
	if !on {
		return recentChip{}, false
	}
	switch o.kind {
	case schedWaiting:
		c := recentChip{Text: "Deleting at a later scheduled run ⏳", State: "wait"}
		if _, at, ok := strings.Cut(o.reason, "eligible at "); ok {
			if t, e := time.Parse(time.RFC3339, at); e == nil {
				c.Tip = "Can be deleted from " + t.Local().Format("Mon 2 Jan 2006, 15:04:05 MST")
			}
		}
		return c, true
	case schedFailed:
		return recentChip{Text: "Not deleted ✗ " + scheduledWhy(platform, "", o.reason) + " · by schedule", State: "failed"}, true
	}
	return recentChip{}, false
}

// scheduledURL is where Logs lists a workspace's scheduled runs.
func scheduledURL(ws string) string { return "/activity#scheduled-" + url.PathEscape(ws) }

// scheduledProblem is the dashboard problem of a schedule whose last
// finished run failed, with its one fix. A later run that works clears it.
func (a *App) scheduledProblem(ws pluginapi.Workspace) (string, fixAction, bool) {
	if !scheduleOn(ws) {
		return "", fixAction{}, false
	}
	runs, _ := a.scheduled(ws.ID)
	for _, r := range runs {
		if r.status == "running" {
			continue
		}
		details := fixAction{Label: "See details", URL: scheduledURL(ws.ID)}
		reason := r.report.Reason
		switch {
		case r.status == "interrupted":
			return "The scheduled delete was interrupted before it finished.", details, true
		case strings.Contains(reason, "credential"):
			return "The scheduled delete couldn't run: ChatKeeper has no working token to delete with.", fixAction{Label: "Paste your token", URL: connectURL(ws.ID)}, true
		case strings.Contains(reason, "archive unavailable") || strings.Contains(reason, "cannot enumerate archive"):
			return "The scheduled delete couldn't run: the archive folder can't be read.", details, true
		case reason != "" && !strings.Contains(reason, "rate limit"):
			return "The scheduled delete couldn't run.", details, true
		}
		failed := 0
		for _, t := range r.report.Threads {
			if scheduledKind(t) == schedFailed {
				failed++
			}
		}
		if failed > 0 {
			return "The scheduled delete couldn't delete " + core.Plural(failed, "thread", "threads") + ".", details, true
		}
		return "", fixAction{}, false
	}
	return "", fixAction{}, false
}

// scheduledRunRow is one scheduled run on Logs.
type scheduledRunRow struct {
	When    when
	Summary string
	Failed  bool
	Threads []scheduledThreadRow
	More    int
}

type scheduledThreadRow struct {
	URL, Label, Title string
	Result, Reason    string
}

// scheduledThreadsShown is how many threads of one run Logs lists.
const scheduledThreadsShown = 50

// scheduledRows lists the workspace's scheduled runs for Logs: what each
// did, and every thread it deleted, kept, deferred or failed on, with the
// reason as recorded.
func (a *App) scheduledRows(ctx context.Context, running *app.Running) []scheduledRunRow {
	ws := running.Entry.Workspace
	runs, _ := a.scheduled(ws.ID)
	now := time.Now()
	out := []scheduledRunRow{}
	for _, r := range runs {
		row := scheduledRunRow{When: at(r.at, now)}
		n := map[string]int{}
		messages := 0
		for _, t := range r.report.Threads {
			kind := scheduledKind(t)
			n[kind]++
			if kind == schedDeleted {
				messages += deletedCount(t)
			}
			if kind == schedUnmarked || kind == schedCleaned {
				continue
			}
			if len(row.Threads) >= scheduledThreadsShown {
				row.More++
				continue
			}
			k := pluginapi.Key{Channel: t.Channel, RootTS: t.RootTS}
			row.Threads = append(row.Threads, scheduledThreadRow{URL: viewURL(ws.ID, k), Label: a.threadLabel(ctx, running, k), Title: threadTitle(k), Result: t.Status, Reason: pluginapi.Redact(t.Reason)})
		}
		parts := []string{}
		switch r.status {
		case "running":
			parts = append(parts, "Running now")
		case "interrupted":
			parts, row.Failed = append(parts, "Interrupted before it finished"), true
		}
		if reason := r.report.Reason; reason != "" && r.status != "running" {
			parts = append(parts, pluginapi.Redact(reason))
			row.Failed = row.Failed || !strings.Contains(reason, "rate limit")
		}
		if n[schedDeleted] > 0 {
			parts = append(parts, "deleted "+core.Plural(n[schedDeleted], "thread", "threads")+" ("+pluralMessages(messages)+")")
		}
		for _, c := range []struct{ kind, word string }{{schedKept, "kept"}, {schedFailed, "failed"}, {schedWaiting, "waiting"}, {schedCleaned, "already deleted"}, {schedUnmarked, "not marked"}} {
			if n[c.kind] > 0 {
				parts = append(parts, strconv.Itoa(n[c.kind])+" "+c.word)
			}
		}
		if n[schedFailed] > 0 {
			row.Failed = true
		}
		if len(parts) == 0 {
			parts = append(parts, "Nothing to delete")
		}
		row.Summary = strings.Join(parts, " · ")
		out = append(out, row)
	}
	return out
}
