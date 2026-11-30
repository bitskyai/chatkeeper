package web

import (
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/logging"
	"net/http"
	"sort"
	"strings"
	"time"
)

// logsPage is reachable only through the administrator session gate.
func (a *App) logsPage(w http.ResponseWriter, r *http.Request, csrf string) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	filter := r.URL.Query().Get("filter")
	if len(filter) > 200 {
		http.Error(w, "Filter is too long", 400)
		return
	}
	limit := 200
	if r.URL.Query().Get("download") == "1" {
		limit = 100000
	}
	lines, e := logging.Tail(a.opts.Home, filter, limit)
	if e != nil {
		http.Error(w, "Cannot read logs", 500)
		return
	}
	// The writer already redacts credentials. Reading never emits raw HTML.
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="chatkeeper.log"`)
		fmt.Fprintln(w, strings.Join(lines, "\n"))
		return
	}
	// Logs is the technical view: Check now, the scan report, recent runs
	// with their step states, what each scheduled delete did and why, and
	// every capture event, per workspace.
	pg := page{Title: "Logs", Kind: "logs", CSRF: csrf, Filter: filter, Text: strings.Join(lines, "\n")}
	now := time.Now()
	var list []*app.Running
	if a.Manager != nil {
		pg.Error, list = a.Manager.Failure(), a.Manager.List()
	}
	for _, running := range list {
		health := running.Runtime.Health()
		wr := workspaceRow{ID: running.Entry.Workspace.ID, Transport: transportLabel(running), CSRF: csrf}
		if health.ErrorClass != "" {
			wr.Error = health.ErrorClass
			if health.LastError != "" {
				wr.Error += ": " + health.LastError
			}
		}
		events := running.Runtime.Activity()
		if len(events) > 50 {
			events = events[:50]
		}
		wr.Activity = activityRows(events, now)
		wr.Runs = a.recentRuns(r.Context(), running, 20)
		wr.Scheduled = a.scheduledRows(r.Context(), running)
		wr.Check = a.checkPanel(r.Context(), running)
		pg.Workspaces = append(pg.Workspaces, wr)
	}
	sort.Slice(pg.Workspaces, func(i, j int) bool { return pg.Workspaces[i].ID < pg.Workspaces[j].ID })
	a.render(w, pg)
}
