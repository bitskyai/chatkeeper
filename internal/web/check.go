package web

import (
	"context"

	"github.com/bitskyai/chatkeeper/internal/app"

	"net/http"

	"time"
)

func (a *App) running(id string) *app.Running {
	for _, running := range a.Manager.List() {
		if running.Entry.Workspace.ID == id {
			return running
		}
	}
	return nil
}

// checkTimeout bounds one Check now; it runs in the background, so leaving
// the page does not cancel it.
var checkTimeout = 10 * time.Minute

// startCheck runs Check now in the background unless one is running.
func (a *App) startCheck(id string) {
	a.reportMu.Lock()
	if c := a.checks[id]; c != nil && c.running {
		a.reportMu.Unlock()
		return
	}
	state := &checkState{running: true, started: time.Now()}
	if old := a.checks[id]; old != nil {
		state.report = old.report
	}
	a.checks[id] = state
	a.reportMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, checkTimeout)
		report := a.Manager.CheckNow(ctx, id)
		cancel()
		a.reportMu.Lock()
		state.running, state.report = false, &report
		a.reportMu.Unlock()
	}()
}

// checkPanel is the workspace's Check now state, or nil before the first.
func (a *App) checkPanel(ctx context.Context, running *app.Running) *checkView {
	a.reportMu.Lock()
	c := a.checks[running.Entry.Workspace.ID]
	var state checkState
	if c != nil {
		state = *c
	}
	a.reportMu.Unlock()
	if c == nil {
		return nil
	}
	report := state.report
	if state.running {
		report = nil
	}
	v := a.newCheckView(ctx, running, report, state.running, state.started)
	v.Workspace = running.Entry.Workspace.ID
	return v
}

func (a *App) renderCheckPanel(w http.ResponseWriter, r *http.Request, running *app.Running) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	v := a.checkPanel(r.Context(), running)
	if v == nil {
		v = &checkView{Workspace: running.Entry.Workspace.ID}
	}
	_ = adminPages.ExecuteTemplate(w, "checkpanel", v)
}
