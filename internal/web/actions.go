package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/cleanup"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/export"
	"github.com/bitskyai/chatkeeper/internal/search"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// actionTimeout bounds one workflow step; a delete paces its API calls.
const actionTimeout = 10 * time.Minute

// actionHost runs workflow-step actions for one workspace. It owns the
// goroutine so a delete can suspend capture (stopping the session that
// received the request) and still report its result.
type actionHost struct {
	a  *App
	id string
}

func (h actionHost) Dispatch(req pluginapi.ActionRequest, complete pluginapi.ActionComplete) {
	h.a.actionJobs.Add(1)
	go func() {
		defer h.a.actionJobs.Done()
		result, err := pluginapi.ActionResult{}, error(nil)
		func() {
			defer func() {
				if v := recover(); v != nil {
					err = errors.New("ChatKeeper hit an internal error running this step")
				}
			}()
			ctx, cancel := context.WithTimeout(h.a.ctx, actionTimeout)
			defer cancel()
			result, err = h.a.runAction(ctx, h.id, req)
		}()
		status := "ok"
		if err != nil {
			status = "error"
		}
		slog.Info("workflow step result", "workspace", h.id, "action", req.Action, "channel", req.Thread.Channel, "root", req.Thread.RootTS, "status", status, "error", errText(err))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		complete(ctx, result, err)
	}()
}

func errText(e error) string {
	if e == nil {
		return ""
	}
	return pluginapi.Redact(e.Error())
}

func (a *App) runAction(ctx context.Context, id string, req pluginapi.ActionRequest) (pluginapi.ActionResult, error) {
	entry, ok := a.Manager.Entry(id)
	if !ok {
		return pluginapi.ActionResult{}, errors.New("this ChatKeeper workspace is not running; check Settings")
	}
	if !entry.Workspace.WorkflowSteps {
		return pluginapi.ActionResult{}, errors.New("workflow steps are turned off in ChatKeeper Settings")
	}
	switch req.Action {
	case pluginapi.ActionExportThread:
		return a.exportAction(ctx, entry, req)
	case pluginapi.ActionArchiveThread:
		return a.archiveAction(ctx, entry, req)
	case pluginapi.ActionSaveFile:
		return a.saveFileAction(ctx, entry, req)
	case pluginapi.ActionDeleteThread:
		return a.deleteAction(ctx, entry, req)
	case pluginapi.ActionSearchArchive:
		return a.searchAction(ctx, entry, req)
	}
	return pluginapi.ActionResult{}, errors.New("this step is not supported by this ChatKeeper version; update ChatKeeper")
}

func validThread(k pluginapi.Key) error {
	if k.Channel == "" || k.RootTS == "" {
		return errors.New("no message given: set the step's message link (or channel and message)")
	}
	return nil
}

// archiveThread captures the thread now (the step is the trigger) and builds
// its export from the stored, verified archive.
func (a *App) archiveThread(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (export.Thread, error) {
	ws := entry.Workspace
	if e := validThread(req.Thread); e != nil {
		return export.Thread{}, e
	}
	if ws.Trigger.Who == "owner" && !slices.Contains(ws.Trigger.Owners, req.Actor) {
		return export.Thread{}, errors.New("only the archive owners set in ChatKeeper can archive; set the step's person to the person who reacted")
	}
	snap, e := a.Manager.ArchiveNow(ctx, ws.ID, req.Thread)
	if e != nil {
		return export.Thread{}, e
	}
	t, e := export.Build(ctx, ws.ID, snap, entry.Plugin.Content(), a.archiveURL(ws.ID, req.Thread), time.Now())
	if e != nil {
		return export.Thread{}, errors.New("ChatKeeper could not read the archived thread")
	}
	return t, nil
}

// exportDir is the workspace's export folder.
func (a *App) exportDir(ws pluginapi.Workspace) string {
	if ws.ExportDir != "" {
		return ws.ExportDir
	}
	return filepath.Join(a.opts.Home, "exports", fileSafe(ws.ID))
}

// writeFile atomically writes a private file, creating its folder.
func writeFile(path string, data []byte) error {
	if e := os.MkdirAll(filepath.Dir(path), 0o700); e != nil {
		return e
	}
	tmp := path + ".tmp"
	if e := os.WriteFile(tmp, data, 0o600); e != nil {
		return e
	}
	return os.Rename(tmp, path)
}

// saveExport writes the full JSON export to the export folder so local tools
// (or a synced cloud folder) pick it up.
func (a *App) saveExport(ws pluginapi.Workspace, t export.Thread) (string, error) {
	path := filepath.Join(a.exportDir(ws), "json", fileSafe(t.Channel), fileSafe(t.RootTS)+".json")
	return path, writeFile(path, []byte(t.JSON()))
}

func (a *App) saveFileAction(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (pluginapi.ActionResult, error) {
	format := strings.ToLower(strings.TrimSpace(req.Format))
	ext := map[string]string{"": ".json", pluginapi.FormatJSON: ".json", pluginapi.FormatMarkdown: ".md", pluginapi.FormatText: ".txt"}[format]
	if ext == "" {
		return pluginapi.ActionResult{}, errors.New("format must be json, markdown or text")
	}
	sub := ""
	if f := strings.TrimSpace(req.Folder); f != "" {
		sub = fileSafe(f)
		if len(sub) > 80 {
			sub = sub[:80]
		}
	}
	t, e := a.archiveThread(ctx, entry, req)
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	render := map[string]func(export.Thread) string{".json": export.Thread.JSON, ".md": export.Thread.Markdown, ".txt": export.Thread.Text}[ext]
	data := []byte(render(t))
	name := suggestedName(t) + " " + fileSafe(t.RootTS) + ext
	path := filepath.Join(a.exportDir(entry.Workspace), sub, name)
	if e := writeFile(path, data); e != nil {
		return pluginapi.ActionResult{}, errors.New("the thread is archived, but ChatKeeper could not write the file; check the export folder in Settings > Workflow steps")
	}
	return pluginapi.ActionResult{Outputs: map[string]any{"file_path": path, "file_name": name, "bytes": len(data), "title": t.Title, "message_count": t.MessageCount, "archive_link": t.ArchiveLink}}, nil
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._ -]+`)

func fileSafe(s string) string {
	s = unsafeName.ReplaceAllString(s, "_")
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", "_")
	}
	s = strings.Trim(s, ". ")
	if s == "" {
		return "_"
	}
	return s
}

// suggestedName is "YYYY-MM-DD title", safe as a file name on any system.
func suggestedName(t export.Thread) string {
	name := strings.TrimSpace(unsafeName.ReplaceAllString(t.Title, " "))
	if r := []rune(name); len(r) > 80 {
		name = strings.TrimSpace(string(r[:80]))
	}
	if name == "" {
		name = "thread " + t.RootTS
	}
	if len(t.Messages) > 0 && len(t.Messages[0].Time) >= 10 {
		name = t.Messages[0].Time[:10] + " " + name
	}
	return name
}

func (a *App) archiveAction(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (pluginapi.ActionResult, error) {
	t, e := a.archiveThread(ctx, entry, req)
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	path, e := a.saveExport(entry.Workspace, t)
	if e != nil {
		return pluginapi.ActionResult{}, errors.New("the thread is archived, but ChatKeeper could not write its JSON file")
	}
	return pluginapi.ActionResult{Outputs: map[string]any{
		"archive_link":  t.ArchiveLink,
		"archive_id":    t.Workspace + "/" + t.Channel + "/" + t.RootTS,
		"thread_link":   t.Permalink,
		"thread_title":  t.Title,
		"message_count": t.MessageCount,
		"json_path":     path,
	}}, nil
}

// fit applies the platform's output limit to one rendering.
func fit(t export.Thread, limit int, render func(export.Thread) string) (string, bool) {
	if limit <= 0 {
		return render(t), false
	}
	return export.Fit(t, limit, render)
}

func (a *App) exportAction(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (pluginapi.ActionResult, error) {
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = pluginapi.FormatAll
	}
	if !slices.Contains([]string{pluginapi.FormatAll, pluginapi.FormatJSON, pluginapi.FormatMarkdown, pluginapi.FormatText}, format) {
		return pluginapi.ActionResult{}, errors.New("format must be all, json, markdown or text")
	}
	t, e := a.archiveThread(ctx, entry, req)
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	if _, e := a.saveExport(entry.Workspace, t); e != nil {
		slog.Warn("workflow export file not written", "workspace", t.Workspace)
	}
	out := map[string]any{
		"thread_json": "", "thread_markdown": "", "thread_text": "",
		"title":         t.Title,
		"file_name":     suggestedName(t),
		"message_count": t.MessageCount,
		"participants":  t.ParticipantIDs(),
		"permalink":     t.Permalink,
		"channel_id":    t.Channel,
		"root_ts":       t.RootTS,
		"archive_link":  t.ArchiveLink,
		"export_link":   t.ArchiveLink + "/export.json",
	}
	truncated := false
	for _, f := range []struct {
		format, name string
		render       func(export.Thread) string
	}{{pluginapi.FormatJSON, "thread_json", export.Thread.JSON}, {pluginapi.FormatMarkdown, "thread_markdown", export.Thread.Markdown}, {pluginapi.FormatText, "thread_text", export.Thread.Text}} {
		if format != pluginapi.FormatAll && format != f.format {
			continue
		}
		s, cut := fit(t, req.OutputLimit, f.render)
		out[f.name], truncated = s, truncated || cut
	}
	out["truncated"] = truncated
	return pluginapi.ActionResult{Outputs: out}, nil
}

func (a *App) deleteAction(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (pluginapi.ActionResult, error) {
	ws := entry.Workspace
	k := req.Thread
	if e := validThread(k); e != nil {
		return pluginapi.ActionResult{}, e
	}
	if !ws.Cleanup.Enabled {
		return pluginapi.ActionResult{}, errors.New("cleanup is turned off for this workspace; turn it on in ChatKeeper Settings > Cleanup")
	}
	approval := ws.CleanupApproval()
	if req.Actor == "" || !slices.Contains(approval.Owners, req.Actor) {
		return pluginapi.ActionResult{}, errors.New("only the cleanup owners set in ChatKeeper can delete; set the step's person to the person who reacted")
	}
	runID, e := a.claimCleanupRun(ws.ID, "Workflow step: delete thread")
	if e != nil {
		return pluginapi.ActionResult{}, errors.New("cannot start cleanup")
	}
	if runID == 0 {
		return pluginapi.ActionResult{}, errors.New("another cleanup is running; run the workflow again when it finishes")
	}
	report := cleanup.Report{Workspace: ws.ID, Reason: "Workflow step: cannot suspend capture"}
	defer func() {
		b, _ := json.Marshal(report)
		_, _ = a.db.Exec("UPDATE cleanup_runs SET report=?,status='complete' WHERE id=?", string(b), runID)
	}()
	resume, e := a.Manager.SuspendCapture(ws.ID)
	if e != nil {
		return pluginapi.ActionResult{}, errors.New("cannot pause capture for cleanup")
	}
	defer resume()
	store, e := storage.Open(ws.Storage)
	if e != nil {
		report.Reason = "Workflow step: archive unavailable"
		return pluginapi.ActionResult{}, errors.New("the archive is unavailable")
	}
	defer store.Close()
	if snap, e := store.Read(ctx, k); e != nil || snap == nil {
		report.Reason = "Workflow step: thread not archived"
		return pluginapi.ActionResult{}, errors.New("this thread is not archived: add the ChatKeeper Archive thread step before this one")
	}
	preview := cleanup.RunThread(ctx, ws, store, k)
	report = preview
	thread, found := reportThread(preview, k)
	if !found {
		return pluginapi.ActionResult{}, errors.New("this thread is not archived: add the ChatKeeper Archive thread step before this one")
	}
	before := deletedCount(thread)
	outputs := map[string]any{"status": thread.Status, "deleted_count": 0, "archive_link": a.archiveURL(ws.ID, k)}
	switch thread.Status {
	case "cleaned":
		return pluginapi.ActionResult{Outputs: outputs}, nil
	case "dry-run":
	default:
		return pluginapi.ActionResult{}, threadError(thread)
	}
	token, _, e := a.Secrets.Get(ws.Cleanup.TokenEnv)
	if e != nil || token == "" {
		report.Reason = "Workflow step: deletion credential missing"
		return pluginapi.ActionResult{}, errors.New("the deletion credential is missing or invalid; fix it in ChatKeeper Settings > Cleanup")
	}
	driver, e := entry.Plugin.NewCleanupDriver(ctx, ws, pluginapi.Env{Credentials: pluginapi.Credentials{"cleanup_token": token}, HTTP: a.opts.HTTP})
	if e != nil {
		report.Reason = "Workflow step: deletion credential invalid"
		return pluginapi.ActionResult{}, errors.New("the deletion credential is missing or invalid; fix it in ChatKeeper Settings > Cleanup")
	}
	report = cleanup.ApplyBoundThread(ctx, ws, store, driver, k, preview, func(progress cleanup.Report) {
		b, _ := json.Marshal(progress)
		_, _ = a.db.Exec("UPDATE cleanup_runs SET report=? WHERE id=?", string(b), runID)
	})
	if a.Manager.Search != nil {
		_ = a.Manager.Search.Sync(a.ctx, ws.ID, k)
	}
	thread, found = reportThread(report, k)
	if !found {
		return pluginapi.ActionResult{}, errors.New("cleanup did not report this thread: " + report.Reason)
	}
	if thread.Status != "deleted" && thread.Status != "cleaned" {
		return pluginapi.ActionResult{}, threadError(thread)
	}
	outputs["status"] = thread.Status
	outputs["deleted_count"] = deletedCount(thread) - before
	return pluginapi.ActionResult{Outputs: outputs}, nil
}

func reportThread(r cleanup.Report, k pluginapi.Key) (cleanup.Thread, bool) {
	for _, t := range r.Threads {
		if t.Channel == k.Channel && t.RootTS == k.RootTS {
			return t, true
		}
	}
	return cleanup.Thread{}, false
}

func deletedCount(t cleanup.Thread) int {
	n := 0
	for _, r := range t.Results {
		if r.Status == "deleted" {
			n++
		}
	}
	return n
}

func threadError(t cleanup.Thread) error {
	reason := t.Reason
	if reason == "" {
		reason = "see ChatKeeper > Cleanup for details"
	}
	return fmt.Errorf("not deleted (%s): %s", t.Status, pluginapi.Redact(reason))
}

const maxSearchResults = 20

type searchResult struct {
	Title       string `json:"title"`
	Snippet     string `json:"snippet"`
	Channel     string `json:"channel"`
	RootTS      string `json:"root_ts"`
	ArchiveLink string `json:"archive_link"`
}

func (a *App) searchAction(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (pluginapi.ActionResult, error) {
	q := strings.TrimSpace(req.Query)
	if q == "" {
		return pluginapi.ActionResult{}, errors.New("enter words to search for")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 5
	}
	limit = min(limit, maxSearchResults)
	if a.Manager.Search == nil {
		return pluginapi.ActionResult{}, errors.New("search is unavailable")
	}
	page, e := a.Manager.Search.Search(ctx, search.Query{Q: q, Workspace: entry.Workspace.ID, Limit: limit})
	if errors.Is(e, search.ErrQuery) {
		return pluginapi.ActionResult{}, errors.New("ChatKeeper could not read that search; try simpler words")
	}
	if e != nil {
		return pluginapi.ActionResult{}, errors.New("search is unavailable right now; try again shortly")
	}
	lines, results := []string{}, []searchResult{}
	for i, hit := range page.Results {
		if i >= limit {
			break
		}
		r := searchResult{Title: firstLine(hit.Snippet), Snippet: hit.Snippet, Channel: hit.Channel, RootTS: hit.RootTS, ArchiveLink: a.archiveURL(entry.Workspace.ID, pluginapi.Key{Channel: hit.Channel, RootTS: hit.RootTS})}
		line := fmt.Sprintf("%d. %s %s", i+1, r.Title, r.ArchiveLink)
		lines, results = append(lines, line), append(results, r)
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		text = "No archived threads match \"" + firstLine(q) + "\"."
	}
	b, _ := json.Marshal(results)
	return pluginapi.ActionResult{Outputs: map[string]any{"results_text": text, "results_json": string(b), "result_count": len(lines)}}, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if r := []rune(s); len(r) > 120 {
		s = string(r[:119]) + "…"
	}
	return s
}

// archiveURL links to the thread in this ChatKeeper's viewer. Desktop links
// work on the computer running ChatKeeper; a server uses its public host.
func (a *App) archiveURL(id string, k pluginapi.Key) string {
	host := net.JoinHostPort(a.opts.Host, "8787")
	if cfg, e := config.Load(a.opts.Config, false); e == nil {
		host = cfg.Address()
	}
	if a.opts.Mode == "server" {
		for _, h := range a.opts.AllowedHosts {
			if h != "" && h != "localhost" && !config.Loopback(h) {
				host = h
				break
			}
		}
	}
	scheme := "http"
	if a.opts.SecureCookies {
		scheme = "https"
	}
	return scheme + "://" + host + "/view/" + url.PathEscape(id) + "/" + url.PathEscape(k.Channel) + "/" + url.PathEscape(k.RootTS)
}
