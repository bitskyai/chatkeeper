package web

import (
	"log/slog"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A thread saved by a Workflow Builder step never went through the built-in
// workflow, so it has no File or Delete step to wait for. The step is
// remembered so Home and Activity can say what saved it, and show a File or
// Delete chip only when that step really has state for the thread.

// noteStepSave remembers that a step saved the thread; it does nothing when
// the step failed.
func (a *App) noteStepSave(ws string, req pluginapi.ActionRequest, err error) {
	if err != nil || validThread(req.Thread) != nil {
		return
	}
	title := req.Action
	for _, s := range pluginapi.Actions() {
		if s.ID == req.Action {
			title = s.Title
		}
	}
	if _, e := a.db.Exec("INSERT INTO step_saves(workspace,channel,root,step,at) VALUES(?,?,?,?,?) ON CONFLICT(workspace,channel,root) DO UPDATE SET step=excluded.step,at=excluded.at",
		ws, req.Thread.Channel, req.Thread.RootTS, title, time.Now().Unix()); e != nil {
		slog.Warn("could not remember the step that saved a thread", "workspace", ws, "error", e)
	}
}

// stepSavedBy is the title of the step that saved k ("" if none did).
func (a *App) stepSavedBy(ws string, k pluginapi.Key) string {
	var step string
	if a.db.QueryRow("SELECT step FROM step_saves WHERE workspace=? AND channel=? AND root=?", ws, k.Channel, k.RootTS).Scan(&step) != nil {
		return ""
	}
	return step
}

// stepSavedLine is the sentence for a thread a step saved.
func stepSavedLine(step string) string {
	return "Saved by a Workflow Builder step (" + step + ")"
}

// settleStepSaved drops step states that only say "nothing happened yet" or
// "nothing will" for a thread the built-in workflow never acted on: a File
// that is pending or skipped, a Delete that is waiting, pending or kept
// because the thread was already there when Delete was turned on. A step
// that really ran, is scheduled, held or failing stays.
func settleStepSaved(steps map[string]*stepState) {
	for name, s := range steps {
		switch s.Status {
		case statusDone, statusScheduled, statusHeld, statusFailed:
			continue
		}
		delete(steps, name)
	}
}
