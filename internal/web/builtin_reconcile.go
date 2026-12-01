package web

import (
	"context"

	"github.com/bitskyai/chatkeeper/internal/config"

	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"log/slog"

	"strings"
)

// builtinReconcile records which steps are on. A step that changed from off
// to on is marked skipped for every thread already archived, so turning a
// step on (Delete above all) never processes the existing archive.
func (a *App) builtinReconcile(ctx context.Context, entry config.Entry) error {
	ws := entry.Workspace
	now := a.builtin.now()
	// Start (or keep) the delete epoch before reading the archive, so a
	// thread is either listed below or recorded by the baseline.
	ep, on, e := a.syncEpoch(ws)
	if e != nil {
		return e
	}
	// With Delete off, every pending delete is called off. A new epoch
	// already carried or kept each delete pending under the one before it
	// (startEpochLocked); here the markers of the kept ones come off, and a
	// pending delete of any other epoch, which nothing vouches for, is kept.
	reason := keptRule
	if !on {
		reason = keptOff
	}
	if e := a.cancelPendingDeletes(ctx, entry, ep.id, on, reason); e != nil {
		return e
	}
	newly := []string{}
	for _, step := range builtinSteps {
		var n int
		if e := a.db.QueryRow("SELECT count(*) FROM builtin_workflow_steps WHERE workspace=? AND step=?", ws.ID, step).Scan(&n); e != nil {
			return e
		}
		switch on := stepEnabled(ws, step); {
		case on && n == 0:
			newly = append(newly, step)
		case !on && n > 0:
			if _, e := a.db.Exec("DELETE FROM builtin_workflow_steps WHERE workspace=? AND step=?", ws.ID, step); e != nil {
				return e
			}
		}
	}
	if len(newly) == 0 {
		return nil
	}
	store, e := storage.OpenReader(ws.Storage)
	if e != nil {
		return e
	}
	keys, e := store.Keys(ctx)
	_ = store.Close()
	if e != nil {
		return e
	}
	for _, k := range keys {
		r, e := a.loadRun(ws.ID, k)
		if e != nil {
			return e
		}
		if r == nil {
			r = &runState{Steps: map[string]*stepState{}}
		}
		for _, step := range newly {
			s := r.Steps[step]
			// Enabling Delete never replaces an existing keep decision. In
			// particular, off then on must still explain why it was kept.
			if s != nil && (s.Status == statusDone || step == stepDelete && s.Status == statusSkipped) {
				continue
			}
			r.Steps[step] = &stepState{Status: statusSkipped, Error: skippedBefore, At: now.Unix()}
		}
		if e := a.saveRun(ws.ID, k, r, now); e != nil {
			return e
		}
	}
	for _, step := range newly {
		if _, e := a.db.Exec("INSERT OR IGNORE INTO builtin_workflow_steps(workspace,step,enabled_at) VALUES(?,?,?)", ws.ID, step, now.Unix()); e != nil {
			return e
		}
	}
	slog.Info("built-in workflow steps turned on; existing threads skipped", "workspace", ws.ID, "steps", strings.Join(newly, ","), "threads", len(keys))
	return nil
}

// cancelPendingDeletes keeps every pending delete of entry's workspace (only
// those scheduled under another epoch than epoch when older is set) and
// removes their undo-window markers. The caller holds builtin.mu.
func (a *App) cancelPendingDeletes(ctx context.Context, entry config.Entry, epoch string, older bool, reason string) error {
	wid := entry.Workspace.ID
	q := "SELECT channel,root FROM builtin_workflow_runs WHERE workspace=? AND (" + pendingDelete + " OR json_extract(state,'$.steps.delete.status')='" + statusConfirm + "' OR coalesce(json_extract(state,'$.steps.delete.marked'),0)<>0)"
	args := []any{wid}
	if older {
		q += " AND coalesce(json_extract(state,'$.steps.delete.epoch'),'')<>?"
		args = append(args, epoch)
	}
	rows, e := a.db.Query(q, args...)
	if e != nil {
		return e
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
	for _, k := range keys {
		run, e := a.loadRun(wid, k)
		if e != nil || run == nil || run.Steps[stepDelete] == nil {
			continue
		}
		s := run.Steps[stepDelete]
		a.setMarker(ctx, entry, k, s, false)
		if s.Status == statusScheduled || s.Status == statusHeld || s.Status == statusConfirm || s.Status == statusFailed && !s.Final {
			*s = stepState{Status: statusSkipped, Error: reason, At: now.Unix()}
		}
		if e := a.saveRun(wid, k, run, now); e != nil {
			return e
		}
		logStep(wid, k, stepDelete, s)
	}
	return nil
}

// reconcileAll baselines every running built-in workspace.
func (a *App) reconcileBuiltin() {
	a.builtin.mu.Lock()
	defer a.builtin.mu.Unlock()
	for _, r := range a.Manager.List() {
		if e := a.builtinReconcile(a.ctx, r.Entry); e != nil {
			slog.Warn("built-in workflow baseline failed", "workspace", r.Entry.Workspace.ID, "error", errText(e))
		}
	}
}
