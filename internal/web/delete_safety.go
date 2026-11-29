package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Safety gates of the built-in Delete step that need state of their own
// (docs/design/simple-setup.md 3.4, gates 8 and 10).
//
// Only new reactions delete. A delete epoch starts when Delete is turned on
// or the rule that decides what is deleted (trigger, approval, channels)
// changes. Each channel then stays unarmed until capture has read it
// completely under that rule (core.Runtime.OnScanned); a thread archived
// from an unarmed channel is recorded in delete_baseline, and if it is
// already approved when the workflow first sees it, it is saved but kept:
// the reaction predates the rule. Installs that deleted before this gate
// existed start armed (migration 008), so they behave as before.
//
// Brake. When more than deleteBrakeLimit threads are waiting to be deleted
// at once, deletes pause until a person chooses Delete them or Keep them all.

// deleteBrakeLimit is how many threads may wait for deletion at once.
var deleteBrakeLimit = 20

const (
	keptBefore = "kept: reacted before delete was turned on"
	keptAll    = "kept: you chose Keep them all"
	keptOne    = "kept: you chose to keep it"
	// minAgeWait marks a delete waiting for the legacy minimum age; those
	// are not part of the brake's queue.
	minAgeWait = "waiting for the cleanup minimum age"
	heldReason = "paused: too many threads are queued for deletion; choose Delete them or Keep them all"
)

// epochSignature identifies the rule that decides what may be deleted.
func epochSignature(ws pluginapi.Workspace) string {
	b, _ := json.Marshal(struct {
		Trigger, Approval pluginapi.Trigger
		InThread, Auto    bool
		Channels          []string
	}{ws.Trigger, ws.CleanupApproval(), ws.Workflow.Delete.InThread, ws.AutoChannels, ws.Channels})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// syncEpochLocked makes the stored epoch match ws and reports whether every
// channel is armed. ok is false when Delete is off (the epoch is dropped).
// The caller holds epochMu.
func (a *App) syncEpochLocked(ws pluginapi.Workspace) (allArmed, ok bool, err error) {
	if !stepEnabled(ws, stepDelete) {
		if _, e := a.db.Exec("DELETE FROM delete_epochs WHERE workspace=?", ws.ID); e != nil {
			return false, false, e
		}
		_, e := a.db.Exec("DELETE FROM delete_armed WHERE workspace=?", ws.ID)
		return false, false, e
	}
	sig, now := epochSignature(ws), a.builtin.now().Unix()
	var cur string
	e := a.db.QueryRow("SELECT signature, all_armed FROM delete_epochs WHERE workspace=?", ws.ID).Scan(&cur, &allArmed)
	switch {
	case errors.Is(e, sql.ErrNoRows):
		if _, e = a.db.Exec("DELETE FROM delete_armed WHERE workspace=?", ws.ID); e != nil {
			return false, false, e
		}
		_, e = a.db.Exec("INSERT INTO delete_epochs(workspace,signature,since,all_armed) VALUES(?,?,?,0)", ws.ID, sig, now)
		if e == nil {
			slog.Info("delete turned on; threads marked earlier are kept", "workspace", ws.ID)
		}
		return false, e == nil, e
	case e != nil:
		return false, false, e
	case cur == "":
		// Deleting before upgrade: adopt the current rule, stay armed.
		_, e = a.db.Exec("UPDATE delete_epochs SET signature=? WHERE workspace=?", sig, ws.ID)
		return allArmed, e == nil, e
	case cur != sig:
		if _, e = a.db.Exec("UPDATE delete_epochs SET signature=?, since=?, all_armed=0 WHERE workspace=?", sig, now, ws.ID); e != nil {
			return false, false, e
		}
		_, e = a.db.Exec("DELETE FROM delete_armed WHERE workspace=?", ws.ID)
		if e == nil {
			slog.Info("delete rule changed; threads marked earlier are kept", "workspace", ws.ID)
		}
		return false, e == nil, e
	}
	return allArmed, true, nil
}

func (a *App) syncEpoch(ws pluginapi.Workspace) error {
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	_, _, e := a.syncEpochLocked(ws)
	return e
}

// deleteArchived runs on the capture goroutine after every archive save,
// before the thread is queued: a thread from an unarmed channel joins the
// baseline. It never blocks on the workflow worker.
func (a *App) deleteArchived(wid string, k pluginapi.Key) {
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		return
	}
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	all, on, e := a.syncEpochLocked(entry.Workspace)
	if e != nil {
		slog.Warn("delete baseline unavailable", "workspace", wid, "error", errText(e))
		return
	}
	if !on || all {
		return
	}
	var n int
	if e = a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace=? AND channel=?", wid, k.Channel).Scan(&n); e == nil && n > 0 {
		return
	}
	if _, e = a.db.Exec("INSERT OR IGNORE INTO delete_baseline(workspace,channel,root,at) VALUES(?,?,?,?)", wid, k.Channel, k.RootTS, a.builtin.now().Unix()); e != nil {
		slog.Warn("delete baseline not recorded", "workspace", wid, "error", errText(e))
	}
}

// deleteScanned arms channel once capture under the current rule read it
// completely; "" arms every channel. A runtime still running an older rule
// arms nothing.
func (a *App) deleteScanned(ws pluginapi.Workspace, channel string) {
	cur, ok := a.Manager.Entry(ws.ID)
	if !ok || epochSignature(ws) != epochSignature(cur.Workspace) {
		return
	}
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	all, on, e := a.syncEpochLocked(cur.Workspace)
	if e != nil || !on || all {
		return
	}
	if channel == "" {
		_, e = a.db.Exec("UPDATE delete_epochs SET all_armed=1 WHERE workspace=?", ws.ID)
	} else {
		_, e = a.db.Exec("INSERT OR IGNORE INTO delete_armed(workspace,channel,armed_at) VALUES(?,?,?)", ws.ID, channel, a.builtin.now().Unix())
	}
	if e != nil {
		slog.Warn("delete channel not armed", "workspace", ws.ID, "error", errText(e))
	}
}

// takeBaseline reports whether k was archived from an unarmed channel, and
// forgets it.
func (a *App) takeBaseline(ws string, k pluginapi.Key) bool {
	res, e := a.db.Exec("DELETE FROM delete_baseline WHERE workspace=? AND channel=? AND root=?", ws, k.Channel, k.RootTS)
	if e != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// queuedDeletes counts the other threads of ws waiting to be deleted that
// count toward the brake.
func (a *App) queuedDeletes(ws string, k pluginapi.Key) (int, error) {
	var n int
	e := a.db.QueryRow(`SELECT count(*) FROM builtin_workflow_runs WHERE workspace=? AND NOT (channel=? AND root=?)
		AND json_extract(state,'$.steps.delete.status') IN ('scheduled','held')
		AND coalesce(json_extract(state,'$.steps.delete.released'),0)=0
		AND coalesce(json_extract(state,'$.steps.delete.error'),'')<>?`, ws, k.Channel, k.RootTS, minAgeWait).Scan(&n)
	return n, e
}

// brake reports whether deletes of ws are paused, and how many were queued
// when they paused.
func (a *App) brake(ws string) (bool, int) {
	var n int
	if a.db.QueryRow("SELECT queued FROM delete_brake WHERE workspace=?", ws).Scan(&n) != nil {
		return false, 0
	}
	return true, n
}

func (a *App) tripBrake(ws string, queued int) {
	if _, e := a.db.Exec("INSERT INTO delete_brake(workspace,queued,tripped_at) VALUES(?,?,?) ON CONFLICT(workspace) DO UPDATE SET queued=max(queued,excluded.queued)", ws, queued, a.builtin.now().Unix()); e != nil {
		slog.Warn("delete brake not recorded", "workspace", ws, "error", errText(e))
		return
	}
	slog.Warn("delete brake: deletes paused until a person decides", "workspace", ws, "queued", queued)
}

// Brake decisions.
const (
	brakeDelete = "delete"
	brakeKeep   = "keep"
)

// decideBrake applies a person's decision to every paused or queued delete
// of ws: brakeDelete releases them (each still passes every gate),
// brakeKeep keeps them all. It returns how many threads it changed.
func (a *App) decideBrake(ctx context.Context, wid, decision string) (int, error) {
	if decision != brakeDelete && decision != brakeKeep {
		return 0, errors.New("unknown decision")
	}
	a.builtin.mu.Lock()
	defer a.builtin.mu.Unlock()
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		return 0, errors.New("unknown workspace")
	}
	rows, e := a.db.Query("SELECT channel,root FROM builtin_workflow_runs WHERE workspace=? AND json_extract(state,'$.steps.delete.status') IN ('scheduled','held')", wid)
	if e != nil {
		return 0, e
	}
	keys := []pluginapi.Key{}
	for rows.Next() {
		var k pluginapi.Key
		if rows.Scan(&k.Channel, &k.RootTS) == nil {
			keys = append(keys, k)
		}
	}
	_ = rows.Close()
	now := a.builtin.now()
	changed := 0
	for _, k := range keys {
		run, e := a.loadRun(wid, k)
		if e != nil || run == nil {
			continue
		}
		s := run.Steps[stepDelete]
		if s == nil || s.Released || s.Error == minAgeWait {
			continue
		}
		if decision == brakeKeep {
			a.setMarker(ctx, entry, k, s, false)
			*s = stepState{Status: statusSkipped, Error: keptAll, At: now.Unix()}
		} else {
			s.Released = true
			if s.Status == statusHeld {
				s.Status, s.Due, s.Error = statusScheduled, now.Unix(), ""
			}
		}
		if e := a.saveRun(wid, k, run, now); e != nil {
			return changed, e
		}
		logStep(wid, k, stepDelete, s)
		changed++
	}
	_, e = a.db.Exec("DELETE FROM delete_brake WHERE workspace=?", wid)
	slog.Info("delete brake decided", "workspace", wid, "decision", decision, "threads", changed)
	return changed, e
}

// Per-thread actions on a pending delete.
const (
	runKeep      = "keep"
	runDeleteNow = "delete_now"
)

// pendingDeleteAction keeps one thread in the source, or deletes it now instead of
// at the end of its undo window (every gate still applies).
func (a *App) pendingDeleteAction(ctx context.Context, wid string, k pluginapi.Key, action string) error {
	a.builtin.mu.Lock()
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		a.builtin.mu.Unlock()
		return errors.New("unknown workspace")
	}
	run, e := a.loadRun(wid, k)
	if e != nil || run == nil || run.Steps[stepDelete] == nil {
		a.builtin.mu.Unlock()
		return errors.New("this thread has no delete to change")
	}
	s, now := run.Steps[stepDelete], a.builtin.now()
	switch {
	case action == runKeep && s.Status != statusDone && s.Status != statusSkipped:
		a.setMarker(ctx, entry, k, s, false)
		*s = stepState{Status: statusSkipped, Error: keptOne, At: now.Unix()}
	case action == runDeleteNow && (s.Status == statusScheduled || s.Status == statusHeld):
		s.Status, s.Due, s.Error, s.Released = statusScheduled, now.Unix(), "", true
	default:
		a.builtin.mu.Unlock()
		return errors.New("this thread's delete can no longer be changed")
	}
	e = a.saveRun(wid, k, run, now)
	logStep(wid, k, stepDelete, s)
	a.builtin.mu.Unlock()
	if e == nil && action == runDeleteNow {
		a.builtin.enqueue(builtinItem{ws: wid, k: k})
	}
	return e
}
