package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Recent rows read as sentences: the thread's first words, its channel and
// when, then one chip per step (Saved, File when thread files are on,
// Deleted). No ids, timestamps or status codes; the exact local time is the
// tooltip (docs/design/simple-setup.md §5).

type recentRow struct {
	Title, Channel string
	When           when
	Chips          []recentChip
	URL            string
	// Key of the thread, posted by the row's actions; never shown.
	ChannelID, Root string
	// Pending: the delete has not happened yet and can still be kept.
	Pending bool
	// CanDeleteNow: the delete is in its undo window or paused by the
	// brake, so it can also be done at once.
	CanDeleteNow bool
	// DeleteOff: the thread stayed in the platform because nothing deletes.
	DeleteOff bool
	// Retry: the delete failed for good and can be tried again.
	Retry bool
	// Deleted: the thread is gone from the platform; only the saved copy remains.
	Deleted bool
}

type recentChip struct {
	// State is done, wait, kept or failed.
	Text, State, Tip string
}

// recentItem is one triggered or archived thread with its step states.
type recentItem struct {
	k     pluginapi.Key
	at    time.Time
	steps map[string]*stepState
	// sched is what a batch schedule last did with the thread, if anything.
	sched *scheduledOutcome
	// stepSaved is the Workflow Builder step that saved the thread ("" when
	// none did); such a thread shows no File or Delete that is not real.
	stepSaved string
}

// recentItems lists the workspace's most recent threads, newest first.
func (a *App) recentItems(ctx context.Context, running *app.Running, limit int) []*recentItem {
	ws := running.Entry.Workspace
	items := map[pluginapi.Key]*recentItem{}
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
			items[k] = &recentItem{k: k, at: time.Unix(updated, 0), steps: st.Steps}
		}
		_ = rows.Close()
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
				items[k] = &recentItem{k: k, at: modified}
			}
		}
	}
	list := a.settleItems(running, items)
	sort.Slice(list, func(i, j int) bool {
		if !list[i].at.Equal(list[j].at) {
			return list[i].at.After(list[j].at)
		}
		return list[i].k.RootTS > list[j].k.RootTS
	})
	if len(list) > limit {
		list = list[:limit]
	}
	return list
}

// itemsFor reads exactly the threads keys, in that order, however long ago
// they ran: Activity's queue of threads waiting for a person.
func (a *App) itemsFor(running *app.Running, keys []pluginapi.Key) []*recentItem {
	ws := running.Entry.Workspace
	items := map[pluginapi.Key]*recentItem{}
	for _, k := range keys {
		var raw string
		var updated int64
		if a.db.QueryRow("SELECT state,updated FROM builtin_workflow_runs WHERE workspace=? AND channel=? AND root=?", ws.ID, k.Channel, k.RootTS).Scan(&raw, &updated) != nil {
			continue
		}
		var st runState
		if json.Unmarshal([]byte(raw), &st) != nil {
			continue
		}
		it := &recentItem{k: k, at: time.Unix(updated, 0), steps: st.Steps}
		if running.Store != nil {
			if modified, _ := running.Store.Modified(k); modified.After(it.at) {
				it.at = modified
			}
		}
		items[k] = it
	}
	a.settleItems(running, items)
	out := make([]*recentItem, 0, len(items))
	for _, k := range keys {
		if it := items[k]; it != nil {
			out = append(out, it)
		}
	}
	return out
}

// settleItems adds what the batch schedule and Workflow Builder steps did
// to items, and lists them.
func (a *App) settleItems(running *app.Running, items map[pluginapi.Key]*recentItem) []*recentItem {
	ws := running.Entry.Workspace
	// A thread the schedule deleted, kept or failed on is news from then.
	if _, outcomes := a.scheduled(ws.ID); len(outcomes) > 0 {
		for k, o := range outcomes {
			it := items[k]
			if it == nil {
				continue
			}
			it.sched = o
			if (o.kind == schedDeleted || o.kind == schedKept || o.kind == schedFailed && scheduleOn(ws)) && o.at.After(it.at) {
				it.at = o.at
			}
		}
	}
	list := make([]*recentItem, 0, len(items))
	for _, it := range items {
		if step := a.stepSavedBy(ws.ID, it.k); step != "" {
			it.stepSaved = step
			settleStepSaved(it.steps)
		}
		list = append(list, it)
	}
	return list
}

// recentRows prepares the last limit threads for the dashboard and Rules.
func (a *App) recentRows(ctx context.Context, running *app.Running, limit int) []recentRow {
	now := time.Now()
	out := []recentRow{}
	for _, it := range a.recentItems(ctx, running, limit) {
		out = append(out, a.recentRow(ctx, running, it, now))
	}
	return out
}

// recentRow is one thread's title, channel and chips.
func (a *App) recentRow(ctx context.Context, running *app.Running, it *recentItem, now time.Time) recentRow {
	ws := running.Entry.Workspace
	platform := running.Entry.Plugin.Manifest().Name
	row := recentRow{URL: viewURL(ws.ID, it.k), Channel: channelLabel(running, it.k.Channel), When: at(it.at, now), ChannelID: it.k.Channel, Root: it.k.RootTS}
	row.Title = a.rootTitle(ctx, running, it.k)
	if row.Title == "" {
		row.Title = "A thread"
		if t := postedAt(it.k.RootTS); !t.IsZero() {
			row.Title = "A thread from " + t.Local().Format("2 Jan 15:04")
		}
	} else {
		row.Title = "“" + row.Title + "”"
	}
	row.Chips = append(row.Chips, recentChip{Text: "Saved ✓", State: "done", Tip: "Saved and checked in " + ws.Storage})
	if it.stepSaved != "" {
		row.Chips = append(row.Chips, recentChip{Text: stepSavedLine(it.stepSaved), State: "done", Tip: "A Workflow Builder step saved this thread; ChatKeeper's own workflow did not start on it"})
	}
	if ws.Builtin() {
		if c, ok := fileChip(ws, it.steps[stepSave]); ok && (it.stepSaved == "" || it.steps[stepSave] != nil) {
			row.Chips = append(row.Chips, c)
		}
		if d := it.steps[stepDelete]; d != nil {
			row.Chips = append(row.Chips, deleteChip(platform, d, now))
			row.Pending = d.Status == statusScheduled || d.Status == statusHeld || d.Status == statusConfirm || d.Status == statusFailed && !d.Final
			row.CanDeleteNow = d.Status == statusScheduled || d.Status == statusHeld || d.Status == statusConfirm
			row.Retry = d.Status == statusFailed && d.Final
			row.Deleted = d.Status == statusDone
		} else if deleteIsOff(ws, it) {
			row.DeleteOff = true
			row.Chips = append(row.Chips, recentChip{Text: deleteOffText(platform), State: "kept", Tip: "Nothing is deleted while the Delete step is off"})
		}
	}
	// The batch schedule's result, unless the Delete step already
	// says the thread is gone.
	if it.sched != nil && !row.Deleted {
		if c, ok := scheduledChip(platform, it.sched, scheduleOn(ws)); ok {
			gone := it.sched.kind == schedDeleted || it.sched.kind == schedCleaned
			if d := it.steps[stepDelete]; d != nil && ws.Builtin() {
				if gone {
					// Deleted after the step gave up or kept it.
					row.Chips[len(row.Chips)-1] = c
					row.Pending, row.CanDeleteNow, row.Retry = false, false, false
				}
			} else {
				row.Chips = append(row.Chips, c)
			}
			row.Deleted = gone
		}
	}
	return row
}

// deleteIsOff reports whether a saved thread stayed in the platform simply
// because nothing deletes: the built-in workflow with its Delete step off,
// no delete schedule, and no delete ever decided for this thread. Once
// Delete is turned on the thread gets a delete step state (kept, with its
// own reason), so this is read from the settings and never stored.
func deleteIsOff(ws pluginapi.Workspace, it *recentItem) bool {
	return ws.Builtin() && !deleteOn(ws) && !scheduleOn(ws) && it.steps[stepDelete] == nil && it.sched == nil
}

// deleteOffText is the chip and Activity line of such a thread.
func deleteOffText(platform string) string { return "Kept in " + platform + ": Delete is off" }

func fileChip(ws pluginapi.Workspace, s *stepState) (recentChip, bool) {
	if s == nil {
		if !ws.Workflow.SaveFile.Enabled {
			return recentChip{}, false
		}
		return recentChip{Text: "File ⏳", State: "wait"}, true
	}
	switch s.Status {
	case statusDone:
		return recentChip{Text: "File ✓", State: "done", Tip: s.Path}, true
	case statusFailed:
		return recentChip{Text: "File ✗ could not be written", State: "failed"}, true
	case statusSkipped:
		if !ws.Workflow.SaveFile.Enabled {
			return recentChip{}, false
		}
		return recentChip{Text: "File –", State: "kept", Tip: "Thread files were off when this thread was saved"}, true
	}
	return recentChip{Text: "File ⏳", State: "wait"}, true
}

var keptPeople = regexp.MustCompile(`\(from [0-9]+ (?:person|people)\)`)

// keptWhy turns a kept or called-off delete into words a person reads.
func keptWhy(reason string) string {
	switch {
	case reason == keptBefore:
		return "reacted before delete was turned on"
	case reason == keptAll:
		return "you chose Keep them all"
	case reason == keptOne:
		return "you chose to keep it"
	case reason == keptRule:
		return "the rule changed before it was deleted"
	case reason == keptOff:
		return "delete was turned off before it was deleted"
	case reason == keptChannel:
		return "this channel is no longer included in the rule"
	case reason == keptArchiveEmoji:
		return "the archive reaction changed before it was deleted"
	case reason == keptArchiveRule:
		return "the rule no longer archives it"
	case reason == keptDeleteEmoji:
		return "the delete reaction changed before it was deleted"
	case reason == keptApprovalGone:
		return "its delete approval no longer counts under the new rule"
	case reason == keptReply:
		return "the delete reaction is on a reply, and replies no longer count"
	case reason == keptCarryGone:
		return "the reaction that approved the delete was removed"
	case reason == keptCarryOther:
		return "the reaction that approved the delete was removed; a reaction that was there before the rule changed does not count, a new one will"
	case reason == skippedBefore:
		// Saved before delete was on, so its reaction came first too.
		return "reacted before delete was turned on"
	case strings.Contains(reason, "reaction removed"):
		return "the reaction was removed"
	case reason == errWorkflowChanged.Error():
		return "the rule changed before it was deleted"
	case strings.Contains(reason, "delete-approval reaction"):
		return "only you and the people you chose can delete by reacting"
	case keptPeople.MatchString(reason) || strings.Contains(reason, "another author"):
		return "has messages from other people, which you can't delete"
	case strings.Contains(reason, "can't be deleted"):
		return "some messages can't be deleted with your access"
	}
	return "it was not deleted"
}

// deleteChip is the Deleted chip of a thread whose delete step has state.
func deleteChip(platform string, s *stepState, now time.Time) recentChip {
	switch s.Status {
	case statusDone:
		text := "Deleted ✓"
		if s.Deleted > 0 {
			text += " (" + pluralMessages(s.Deleted) + ")"
		}
		return recentChip{Text: text, State: "done"}
	case statusScheduled:
		if s.Error == minAgeWait {
			return recentChip{Text: "Deleting after the older settings' wait ⏳", State: "wait", Tip: dueTip(s)}
		}
		return recentChip{Text: "Deleting in " + timeLeft(time.Unix(s.Due, 0).Sub(now)) + " ⏳", State: "wait", Tip: dueTip(s)}
	case statusHeld:
		return recentChip{Text: "Waiting for your decision ⏳", State: "wait", Tip: "Too many threads were queued for deletion at once"}
	case statusConfirm:
		return recentChip{Text: "Waiting for you: keep or delete? ⏳", State: "wait", Tip: "ChatKeeper cannot tell whether it was marked before or after Delete was turned on"}
	case statusSkipped:
		return recentChip{Text: "Kept in " + platform + ": " + keptWhy(s.Error), State: "kept"}
	case statusFailed:
		if s.Final {
			return recentChip{Text: "Not deleted ✗ " + platform + " refused. Your saved copy is safe.", State: "failed"}
		}
		return recentChip{Text: "Not deleted yet ✗ trying again soon", State: "failed", Tip: dueTip(s)}
	}
	// waiting or pending
	switch s.Error {
	case "", "waiting for the earlier steps to succeed":
		return recentChip{Text: "Deleting soon ⏳", State: "wait"}
	}
	return recentChip{Text: "Kept in " + platform + ": " + keptWhy(s.Error), State: "kept"}
}

func pluralMessages(n int) string { return core.Plural(n, "message", "messages") }

func dueTip(s *stepState) string {
	if s.Due <= 0 {
		return ""
	}
	return time.Unix(s.Due, 0).Local().Format("Mon 2 Jan 2006, 15:04:05 MST")
}

// timeLeft is a countdown in words: "45 seconds", "8 min", "3 hours".
func timeLeft(d time.Duration) string {
	switch {
	case d <= 0:
		return "a moment"
	case d < time.Minute:
		return core.Plural(max(int(d.Round(time.Second)/time.Second), 1), "second", "seconds")
	case d < time.Hour:
		return fmt.Sprintf("%d min", int((d+30*time.Second)/time.Minute))
	case d < 48*time.Hour:
		return core.Plural(int((d+30*time.Minute)/time.Hour), "hour", "hours")
	}
	return core.Plural(int(d/(24*time.Hour)), "day", "days")
}

// recentView is what the "recent" template needs to post row actions.
type recentView struct {
	Rows                      []recentRow
	CSRF, Workspace, Platform string
	// From is the page the rows are shown on (see back).
	From string
}

func recentList(rows []recentRow, csrf, workspace, platform, from string) recentView {
	return recentView{Rows: rows, CSRF: csrf, Workspace: workspace, Platform: platform, From: from}
}

// rulesURL is the Rules page of a workspace.
func rulesURL(id string) string { return "/workflow?" + url.Values{"workspace": {id}}.Encode() }
