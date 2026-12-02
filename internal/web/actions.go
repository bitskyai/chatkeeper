package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/cleanup"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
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
	"strconv"
	"strings"
	"time"
)

// actionTimeout bounds one workflow step; a delete paces its API calls.
const actionTimeout = 10 * time.Minute

// maxActionJobs bounds concurrently running workflow steps across all
// workspaces; more are rejected with a "busy" error so a burst of workflow
// runs cannot exhaust goroutines, API quota or the archive.
const maxActionJobs = 4

var errBusy error = sayErr("ChatKeeper is busy running other workflow steps. Run the workflow again in a minute.")

var errClosing error = sayErr("ChatKeeper is closing. Run the workflow again once ChatKeeper is open.")

// actionHost runs workflow-step actions for one workspace. It owns the
// goroutine so a delete can suspend capture (stopping the session that
// received the request) and still report its result.
type actionHost struct {
	a  *App
	id string
}

func (h actionHost) Dispatch(req pluginapi.ActionRequest, complete pluginapi.ActionComplete) {
	select {
	case h.a.actionSlots <- struct{}{}:
	default:
		slog.Warn("workflow step rejected: busy", "workspace", h.id, "action", req.Action)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		complete(ctx, pluginapi.ActionResult{}, errBusy)
		return
	}
	// A step may arrive while Close waits for the running ones: it is
	// refused, never added to a wait already under way.
	h.a.actionMu.Lock()
	if h.a.actionsClosed {
		h.a.actionMu.Unlock()
		<-h.a.actionSlots
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		complete(ctx, pluginapi.ActionResult{}, errClosing)
		return
	}
	h.a.actionJobs.Add(1)
	h.a.actionMu.Unlock()
	go func() {
		defer h.a.actionJobs.Done()
		defer func() { <-h.a.actionSlots }()
		result, err := pluginapi.ActionResult{}, error(nil)
		func() {
			defer func() {
				if v := recover(); v != nil {
					slog.Error("workflow step panicked", "workspace", h.id, "action", req.Action, "panic", pluginapi.Redact(fmt.Sprint(v)))
					err = errors.New("internal error")
				}
			}()
			ctx, cancel := context.WithTimeout(h.a.ctx, actionTimeout)
			defer cancel()
			result, err = h.a.runAction(ctx, h.id, req)
		}()
		status := "ok"
		if _, ok := pluginapi.NeedsConfirmation(err); ok {
			status = "confirm"
		} else if err != nil {
			status = "error"
		}
		slog.Info("workflow step result", "workspace", h.id, "action", req.Action, "channel", req.Thread.Channel, "root", req.Thread.RootTS, "status", status, "error", errText(err))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		complete(ctx, result, plainStepError(err))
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
		return pluginapi.ActionResult{}, sayErr(wordsNotRunning)
	}
	if !entry.Workspace.WorkflowSteps {
		return pluginapi.ActionResult{}, sayErr(pluginapi.StepsOffWords)
	}
	switch req.Action {
	case pluginapi.ActionExportThread:
		res, e := a.exportAction(ctx, entry, req)
		a.noteStepSave(id, req, e)
		return res, e
	case pluginapi.ActionArchiveThread:
		res, e := a.archiveAction(ctx, entry, req)
		a.noteStepSave(id, req, e)
		return res, e
	case pluginapi.ActionSaveFile:
		res, e := a.saveFileAction(ctx, entry, req)
		a.noteStepSave(id, req, e)
		return res, e
	case pluginapi.ActionDeleteThread:
		return a.deleteAction(ctx, entry, req)
	case pluginapi.ActionSearchArchive:
		return a.searchAction(ctx, entry, req)
	}
	return pluginapi.ActionResult{}, sayErr("This step is not supported by this version of ChatKeeper. Update ChatKeeper, then run the workflow again.")
}

func validThread(k pluginapi.Key) error {
	if k.Channel == "" || k.RootTS == "" {
		return sayErr("No message was given. In the step, set the message link (or the channel and message), then run the workflow again.")
	}
	return nil
}

// configured reports whether the workspace is set to capture channel.
func configured(ws pluginapi.Workspace, channel string) bool {
	return ws.AutoChannels || slices.Contains(ws.Channels, channel)
}

// channelAccess caches one step's membership answers.
type channelAccess struct {
	req    pluginapi.ActionRequest
	ws     pluginapi.Workspace
	member map[string]bool
	fresh  bool // ask the platform now, never a remembered answer
}

func newChannelAccess(ws pluginapi.Workspace, req pluginapi.ActionRequest) *channelAccess {
	return &channelAccess{req: req, ws: ws, member: map[string]bool{}}
}

// readable decides whether a step may return content from channel: only to
// a platform-attested person (VerifiedActor) who is a member of it, public
// or private. The step's Person input is chosen by whoever built the
// workflow, and Slack lets guests run workflows ("A guest can only run
// workflows they have permission to use",
// https://slack.com/help/articles/202518103), so neither the Person nor a
// public channel proves the reader may see it. Every unknown answer denies.
func (c *channelAccess) readable(ctx context.Context, channel string) (bool, error) {
	if !configured(c.ws, channel) || c.req.Access == nil || c.req.VerifiedActor == "" {
		return false, nil
	}
	if v, ok := c.member[channel]; ok {
		return v, nil
	}
	ask := c.req.Access.Member
	if c.fresh {
		ask = c.req.Access.MemberNow
	}
	m, e := ask(ctx, c.req.VerifiedActor, channel)
	if e != nil {
		return false, e
	}
	c.member[channel] = m
	return m, nil
}

var errAccessUnknown error = sayErr("ChatKeeper could not check who may read this channel. Run the workflow again in a minute.")

// confirmReader asks the step's person to confirm, once, who is reading.
func confirmReader(req pluginapi.ActionRequest, prompt string) error {
	if req.Actor == "" {
		return sayErr(wordsNoReader)
	}
	return &pluginapi.ConfirmError{Prompt: prompt}
}

// requireReadable admits a thread step on channel only for a confirmed
// person who is a member of it, asking the step's person to confirm first.
func requireReadable(ctx context.Context, ws pluginapi.Workspace, req pluginapi.ActionRequest) error {
	return requireMember(ctx, newChannelAccess(ws, req))
}

// requireReadableNow is requireReadable on a membership read now.
func requireReadableNow(ctx context.Context, ws pluginapi.Workspace, req pluginapi.ActionRequest) error {
	c := newChannelAccess(ws, req)
	c.fresh = true
	return requireMember(ctx, c)
}

func requireMember(ctx context.Context, c *channelAccess) error {
	ws, req := c.ws, c.req
	if !configured(ws, req.Thread.Channel) {
		return core.ErrNotCaptured
	}
	if req.Access == nil {
		return errAccessUnknown
	}
	if req.VerifiedActor == "" {
		return confirmReader(req, "let this workflow read this thread, from a conversation you are a member of")
	}
	ok, e := c.readable(ctx, req.Thread.Channel)
	switch {
	case e != nil:
		return errAccessUnknown
	case !ok:
		return sayErr("The person who confirmed is not a member of this conversation, so ChatKeeper did nothing. Ask a member to run the workflow.")
	}
	return nil
}

// stepEntry is the workspace's current configuration, as long as it still
// runs workflow steps.
func (a *App) stepEntry(id string) (config.Entry, error) {
	cur, ok := a.Manager.Entry(id)
	if !ok {
		return config.Entry{}, sayErr(wordsNotRunning)
	}
	if !cur.Workspace.WorkflowSteps {
		return config.Entry{}, errStepsOff
	}
	return cur, nil
}

var errStepsOff error = sayErr("ChatKeeper's workflow steps were turned off while this step was running, so it returned nothing. In ChatKeeper open " + pageSettings + " and turn on Run workflow steps.")

var errNotOwner error = sayErr("Only people allowed to save threads can use this step. Open " + pageWorkflow + " to see who they are, or set the step's person to the person who reacted.")

// archiveOwner admits the confirmed person under the archive trigger.
func archiveOwner(ws pluginapi.Workspace, req pluginapi.ActionRequest) error {
	if ws.Trigger.Who == "owner" && !slices.Contains(ws.Trigger.Owners, req.VerifiedActor) {
		return errNotOwner
	}
	return nil
}

// readmit repeats every check that admitted a step under step (the
// configuration it was admitted under), with the settings, the membership
// (asked of the platform now, never a remembered answer) and the owners of
// this moment. It runs at every boundary after which content leaves or a
// message is deleted. Asking the platform takes time, so the settings are
// read once more after its answer. A read step gets back the current
// configuration; a Delete step keeps step, whose deletion settings must
// still hold unchanged.
func (a *App) readmit(ctx context.Context, step config.Entry, req pluginapi.ActionRequest) (config.Entry, error) {
	if req.Action == pluginapi.ActionDeleteThread {
		if e := a.revalidateDeletion(step.Workspace); e != nil {
			return step, e
		}
		if e := requireReadableNow(ctx, step.Workspace, req); e != nil {
			if ctx.Err() != nil {
				e = ctx.Err()
			}
			return step, e
		}
		return step, a.revalidateDeletion(step.Workspace)
	}
	id := step.Workspace.ID
	cur, e := a.stepEntry(id)
	if e != nil {
		return cur, e
	}
	if e := requireReadableNow(ctx, cur.Workspace, req); e != nil {
		if ctx.Err() != nil {
			e = ctx.Err()
		}
		return cur, e
	}
	if cur, e = a.stepEntry(id); e != nil {
		return cur, e
	}
	if !configured(cur.Workspace, req.Thread.Channel) {
		return cur, core.ErrNotCaptured
	}
	return cur, archiveOwner(cur.Workspace, req)
}

// archiveThread captures the thread now (the step is the trigger) and builds
// its export from the stored, verified archive. A capture that ChatKeeper
// itself cut off (a deletion pauses capture) is taken again when capture is
// back; a thread ChatKeeper deleted meanwhile is exported from its saved
// copy. Waiting holds no lock: it never delays a deletion.
//
// Reading, waiting and building take time in which access can be revoked or
// steps turned off, so nothing leaves here, on any path, without
// readmit. The returned configuration is the one it was admitted under.
func (a *App) archiveThread(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (export.Thread, config.Entry, error) {
	id := entry.Workspace.ID
	none := func(e error) (export.Thread, config.Entry, error) { return export.Thread{}, config.Entry{}, e }
	if e := validThread(req.Thread); e != nil {
		return none(e)
	}
	if e := requireReadable(ctx, entry.Workspace, req); e != nil {
		return none(e)
	}
	// requireReadable only admits a confirmed person.
	if e := archiveOwner(entry.Workspace, req); e != nil {
		return none(e)
	}
	snap, fromCopy, e := a.readThread(ctx, entry, req)
	if e != nil {
		return none(e)
	}
	t, buildErr := export.Build(ctx, id, snap, entry.Plugin.Content(), a.archiveURL(id, req.Thread), time.Now())
	if entry, e = a.readmit(ctx, entry, req); e != nil {
		return none(e)
	}
	if buildErr != nil && fromCopy && ctx.Err() == nil {
		return none(sayErr("This thread was already deleted from " + entry.Plugin.Manifest().Name + " after it was saved, so there is nothing else to do. Open " + pageSaved + " to see the saved copy."))
	}
	if buildErr != nil {
		return none(sayErr("ChatKeeper could not read the saved thread. Open " + pageSaved + " to see whether it is there."))
	}
	return t, entry, nil
}

// readThread captures the thread, waiting while ChatKeeper itself holds
// capture back. fromCopy: the snapshot is the saved copy of a thread being
// deleted. The caller authorizes before and after.
func (a *App) readThread(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (snap *pluginapi.Snapshot, fromCopy bool, err error) {
	id := entry.Workspace.ID
	deadline := time.Now().Add(stepPatience)
	for {
		ws := entry.Workspace
		snap, e := a.Manager.ArchiveNow(ctx, id, req.Thread)
		if e == nil {
			return snap, false, nil
		}
		if snap = deletedCopy(ctx, ws, req.Thread, true); snap != nil {
			return snap, true, nil
		}
		if !errors.Is(e, core.ErrInterrupted) {
			return nil, false, e
		}
		if !a.waitForCapture(ctx, ws, req.Thread, deadline) {
			// A long deletion that already started removing this thread is
			// bound to its saved copy, which is complete.
			if snap = deletedCopy(ctx, ws, req.Thread, false); snap != nil {
				return snap, true, nil
			}
			if e := ctx.Err(); e != nil {
				return nil, false, e
			}
			return nil, false, errStepWaited
		}
		// Do not even read the thread again for someone no longer admitted.
		if entry, e = a.readmit(ctx, entry, req); e != nil {
			return nil, false, e
		}
	}
}

// stepPatience is how long a step waits for a deletion (or a restart of
// capture) to end. Slack documents no deadline for an app's own steps, but
// the step's token expires 15 minutes after issue
// (https://docs.slack.dev/authentication/tokens#wfb), up to 10 of which may
// already have gone by on the confirmation.
var stepPatience = 45 * time.Second

const stepPoll = 250 * time.Millisecond

var errStepWaited error = sayErr("ChatKeeper was busy deleting other threads. Run the workflow again in a few minutes.")

// waitForCapture waits until capture of ws runs again or k is wholly deleted.
// False: neither happened before the deadline or the end of ctx.
func (a *App) waitForCapture(ctx context.Context, ws pluginapi.Workspace, k pluginapi.Key, deadline time.Time) bool {
	for a.stepPause(ctx, deadline) {
		if deletedCopy(ctx, ws, k, true) != nil {
			return true
		}
		if a.Manager.IsSuspended(ws.ID) {
			continue
		}
		running, found := false, false
		for _, r := range a.Manager.List() {
			if r.Entry.Workspace.ID == ws.ID {
				found = true
				// Anything but a start under way is for ArchiveNow to report.
				state := r.Runtime.Health().State
				running = r.Paused || state != "" && state != "starting" && state != "stopped"
			}
		}
		if running || !found {
			return true
		}
	}
	return false
}

// stepPause waits one poll interval; false at the deadline or ctx's end.
func (a *App) stepPause(ctx context.Context, deadline time.Time) bool {
	if !time.Now().Before(deadline) {
		return false
	}
	t := time.NewTimer(stepPoll)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// deletedCopy is the saved copy of a thread ChatKeeper deleted from the
// source: every message of it, or (whole false) at least one. Nil otherwise.
func deletedCopy(ctx context.Context, ws pluginapi.Workspace, k pluginapi.Key, whole bool) *pluginapi.Snapshot {
	snap, e := readSnapshot(ctx, ws, k)
	if e != nil || snap == nil || len(snap.Messages) == 0 {
		return nil
	}
	n := 0
	for _, m := range snap.Messages {
		if ts, _ := m["ts"].(string); snap.SourceDeletedAt[ts] != "" {
			n++
		}
	}
	if n == 0 || whole && n < len(snap.Messages) {
		return nil
	}
	return snap
}

// exportDir is the workspace's export folder.
func (a *App) exportDir(ws pluginapi.Workspace) string {
	if ws.ExportDir != "" {
		return ws.ExportDir
	}
	return filepath.Join(a.opts.Home, "exports", fileSafe(ws.ID))
}

// writeFile atomically writes a private file at rel inside dir. Every
// operation goes through an os.Root opened on dir, so no symlink (in a parent
// folder or planted at the file or temporary name) can make it write outside
// dir. The temporary file is created exclusively with a random name in the
// same folder, mode 0600, then renamed over rel; a symlink at rel itself is
// replaced, never followed.
func writeFile(dir, rel string, data []byte) (string, error) {
	rel = filepath.Clean(rel)
	if !filepath.IsLocal(rel) {
		return "", sayErr(wordsExportFolder)
	}
	if e := os.MkdirAll(dir, 0o700); e != nil {
		return "", e
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return "", e
	}
	defer root.Close()
	parent := filepath.Dir(rel)
	if parent != "." {
		if e := root.MkdirAll(parent, 0o700); e != nil {
			return "", e
		}
	}
	var suffix [8]byte
	if _, e := rand.Read(suffix[:]); e != nil {
		return "", e
	}
	tmp := filepath.Join(parent, "."+filepath.Base(rel)+"."+hex.EncodeToString(suffix[:])+".tmp")
	f, e := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscallNoFollow, 0o600)
	if e != nil {
		return "", e
	}
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	if c := f.Close(); e == nil {
		e = c
	}
	if e == nil {
		e = root.Rename(tmp, rel)
	}
	if e != nil {
		_ = root.Remove(tmp)
		return "", e
	}
	return filepath.Join(dir, rel), nil
}

// saveExport writes the full JSON export to the export folder so local tools
// (or a synced cloud folder) pick it up.
func (a *App) saveExport(ws pluginapi.Workspace, t export.Thread) (string, error) {
	return writeFile(a.exportDir(ws), filepath.Join("json", fileSafe(t.Channel), fileSafe(t.RootTS)+".json"), []byte(t.JSON()))
}

func (a *App) saveFileAction(ctx context.Context, entry config.Entry, req pluginapi.ActionRequest) (pluginapi.ActionResult, error) {
	format := strings.ToLower(strings.TrimSpace(req.Format))
	ext := map[string]string{"": ".json", pluginapi.FormatJSON: ".json", pluginapi.FormatMarkdown: ".md", pluginapi.FormatText: ".txt"}[format]
	if ext == "" {
		return pluginapi.ActionResult{}, sayErr("The format must be json, markdown or text. Fix it in the step, then run the workflow again.")
	}
	sub := ""
	if f := strings.TrimSpace(req.Folder); f != "" {
		sub = fileSafe(f)
		if len(sub) > 80 {
			sub = sub[:80]
		}
	}
	t, entry, e := a.archiveThread(ctx, entry, req)
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	f, e := a.saveThreadFile(entry.Workspace, t, format, sub, "")
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	// Writing the file takes time: the title leaves only for someone still
	// admitted now.
	if _, e := a.readmit(ctx, entry, req); e != nil {
		return pluginapi.ActionResult{}, e
	}
	return pluginapi.ActionResult{Outputs: map[string]any{"file_path": f.Path, "file_name": f.Name, "bytes": f.Bytes, "title": t.Title, "message_count": t.MessageCount, "archive_link": t.ArchiveLink}}, nil
}

// savedFile describes a thread file written to the export folder.
type savedFile struct {
	Path, Name string
	Bytes      int
}

// saveThreadFile renders t in format (json, markdown or text; empty is json)
// and writes it to sub (already sanitised, relative) inside the export
// folder. Both workflow modes use it. The name is fixed by the first save,
// "YYYY-MM-DD title ROOT_TS.ext": saving again (after the root was edited,
// say) replaces that same file. prev is the path saved before, if known.
//
// Only files ChatKeeper recorded as this thread's export, still unchanged on
// disk, are replaced or removed (see export_files.go): a name taken by any
// other file gets " (n)" added instead, and earlier copies of this thread
// under other titles are removed only while unchanged.
func (a *App) saveThreadFile(ws pluginapi.Workspace, t export.Thread, format, sub, prev string) (savedFile, error) {
	ext := map[string]string{"": ".json", pluginapi.FormatJSON: ".json", pluginapi.FormatMarkdown: ".md", pluginapi.FormatText: ".txt"}[format]
	if ext == "" {
		return savedFile{}, sayErr("The format must be json, markdown or text. Fix it in the step, then run the workflow again.")
	}
	render := map[string]func(export.Thread) string{".json": export.Thread.JSON, ".md": export.Thread.Markdown, ".txt": export.Thread.Text}[ext]
	data := []byte(render(t))
	failed := sayErr(wordsExportFolder)
	dir := a.exportDir(ws)
	k := pluginapi.Key{Channel: t.Channel, RootTS: t.RootTS}
	if e := os.MkdirAll(dir, 0o700); e != nil {
		return savedFile{}, failed
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return savedFile{}, failed
	}
	defer root.Close()
	if sub != "" && filepath.Clean(sub) != "." {
		if e := root.MkdirAll(sub, 0o700); e != nil {
			return savedFile{}, failed
		}
	}
	own := a.ownExports(root, ws.ID, dir, sub, ext, k)
	rel := ""
	if prev != "" {
		if r, e := filepath.Rel(dir, prev); e == nil && slices.Contains(own, r) {
			rel = r
		}
	}
	if rel == "" && len(own) > 0 {
		rel = own[0]
	}
	if rel == "" {
		if rel, e = freeName(root, sub, suggestedName(t), " "+fileSafe(t.RootTS)+ext); e != nil {
			return savedFile{}, failed
		}
	}
	path, e := writeFile(dir, rel, data)
	if e != nil {
		return savedFile{}, failed
	}
	if e := a.recordExport(ws.ID, dir, rel, k, digest(data)); e != nil {
		slog.Warn("thread file written but not recorded; ChatKeeper will not replace or remove it", "workspace", ws.ID, "channel", k.Channel, "root", k.RootTS)
	}
	for _, old := range own {
		if old == rel {
			continue
		}
		// Hash again right before removing: never remove a file edited since.
		if h, ok := regularHash(root, old); ok && slices.ContainsFunc(a.exportRecords(ws.ID, dir, k), func(r exportRecord) bool { return r.rel == old && r.sha == h }) {
			if root.Remove(old) == nil {
				a.forgetExport(ws.ID, dir, old)
			}
		}
	}
	return savedFile{Path: path, Name: filepath.Base(rel), Bytes: len(data)}, nil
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
	t, entry, e := a.archiveThread(ctx, entry, req)
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	path, e := a.saveExport(entry.Workspace, t)
	if e != nil {
		return pluginapi.ActionResult{}, sayErr(wordsExportFolder)
	}
	// Writing the file takes time: the title leaves only for someone still
	// admitted now.
	if _, e := a.readmit(ctx, entry, req); e != nil {
		return pluginapi.ActionResult{}, e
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
		return pluginapi.ActionResult{}, sayErr("The format must be all, json, markdown or text. Fix it in the step, then run the workflow again.")
	}
	t, entry, e := a.archiveThread(ctx, entry, req)
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	if _, e := a.saveExport(entry.Workspace, t); e != nil {
		slog.Warn("workflow export file not written", "workspace", t.Workspace)
	}
	// Writing the file takes time: the content leaves only for someone
	// still admitted now.
	if _, e := a.readmit(ctx, entry, req); e != nil {
		return pluginapi.ActionResult{}, e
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
	req.Action = pluginapi.ActionDeleteThread // readmit checks it as a Delete step
	ws := entry.Workspace
	k := req.Thread
	if e := validThread(k); e != nil {
		return pluginapi.ActionResult{}, e
	}
	if !ws.Cleanup.Enabled {
		return pluginapi.ActionResult{}, sayErr(wordsDeleteOff)
	}
	// The step's person only says whom to ask: platform automations let
	// the workflow's author fill it with anyone. Deletion needs that person,
	// a cleanup owner, to confirm in the platform (VerifiedActor).
	approval := ws.CleanupApproval()
	if req.Actor == "" || !slices.Contains(approval.Owners, req.Actor) {
		return pluginapi.ActionResult{}, sayErr(wordsOnlyDeleters)
	}
	if req.VerifiedActor == "" {
		return pluginapi.ActionResult{}, &pluginapi.ConfirmError{Prompt: confirmDeletePrompt}
	}
	if !slices.Contains(approval.Owners, req.VerifiedActor) {
		return pluginapi.ActionResult{}, sayErr(wordsOnlyDeleters)
	}
	// Owning cleanup is not enough: the confirmed person must also be able
	// to read the conversation, public or private, so an owner outside a
	// private channel cannot authorize deleting its threads.
	if e := requireReadable(ctx, ws, req); e != nil {
		return pluginapi.ActionResult{}, e
	}
	// The settings may have been reloaded while the person confirmed:
	// deleteArchivedThread revalidates every deletion setting against entry
	// right before deleting.
	//
	// Waiting, checking and rate limits take time: the step is admitted
	// again right before every single delete request and before an answer
	// is given.
	again := func() error {
		_, e := a.readmit(ctx, entry, req)
		return e
	}
	guarded := false
	guard := func(*pluginapi.Snapshot) error {
		guarded = true
		return again()
	}
	outputs, e := a.deleteArchivedThread(ctx, entry, k, "Workflow step", guard, again)
	// Another deletion is running: wait for it, then pass every gate anew.
	// If it deleted this thread, that reports it as already cleaned.
	for deadline := time.Now().Add(stepPatience); errors.Is(e, errCleanupBusy) && a.stepPause(ctx, deadline); {
		if e = a.revalidateDeletion(ws); e != nil {
			break
		}
		outputs, e = a.deleteArchivedThread(ctx, entry, k, "Workflow step", guard, again)
	}
	if !guarded {
		// Nothing was deleted: the answer itself needs the same checks.
		if changed := again(); changed != nil {
			e = changed
		}
	}
	if errors.Is(e, errWorkflowChanged) {
		return pluginapi.ActionResult{}, sayErr(wordsChanged)
	}
	var kept *errKept
	if errors.As(e, &kept) {
		return pluginapi.ActionResult{}, sayErr(wordsKept(ws, kept.reason))
	}
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	if outputs["status"] == "deferred" {
		return pluginapi.ActionResult{}, sayErr(fmt.Sprintf("Not deleted yet: the thread is too recent to delete. It can be deleted after %v; run the workflow again then.", outputs["eligible"]))
	}
	return pluginapi.ActionResult{Outputs: outputs}, nil
}

var errCleanupBusy error = sayErr(wordsCleanupBusy)

// deleteArchivedThread deletes one archived thread from the source through
// every cleanup gate: cleanup enabled, one cleanup at a time, capture
// suspended, archive complete with the owner's approval on the root, minimum
// age, and a delete bound to its preview. Callers authorize the request
// first. entry is the configuration the request was authorized under: right
// before deleting, revalidateDeletion calls the delete off (errWorkflowChanged)
// if any deletion setting differs now. label prefixes the cleanup log entries. Outputs are status
// (deleted, cleaned or deferred), deleted_count and archive_link; deferred
// also sets eligible (RFC 3339) when known. guard, when set, runs with
// capture suspended right before anything is deleted, on the archived
// snapshot the deletion is bound to; an error from it deletes nothing.
// admit, when set, runs again right before every single delete request
// (each message, each rate-limit retry); an error from it stops the
// deletion there, and the messages not yet deleted stay.
func (a *App) deleteArchivedThread(ctx context.Context, entry config.Entry, k pluginapi.Key, label string, guard func(*pluginapi.Snapshot) error, admit func() error) (map[string]any, error) {
	ws := entry.Workspace
	if !ws.Cleanup.Enabled {
		return nil, sayErr(wordsDeleteOff)
	}
	runID, e := a.claimCleanupRun(ws.ID, label+": delete thread")
	if e != nil {
		return nil, sayErr(wordsCleanupBusy)
	}
	if runID == 0 {
		return nil, errCleanupBusy
	}
	report := cleanup.Report{Workspace: ws.ID, Reason: label + ": cannot suspend capture"}
	defer func() {
		b, _ := json.Marshal(report)
		_, _ = a.db.Exec("UPDATE cleanup_runs SET report=?,status='complete' WHERE id=?", string(b), runID)
	}()
	resume, e := a.Manager.SuspendCapture(ws.ID)
	if errors.Is(e, app.ErrStandby) {
		report.Reason = label + ": workflow step connection not open"
		return nil, sayErr(wordsStepConnection)
	}
	if e != nil {
		return nil, sayErr(wordsCleanupBusy)
	}
	defer resume()
	store, e := storage.Open(ws.Storage)
	if e != nil {
		report.Reason = label + ": archive unavailable"
		return nil, sayErr("ChatKeeper cannot open its saved threads right now. Open " + pageHome + " to see why.")
	}
	defer store.Close()
	snap, e := store.Read(ctx, k)
	if e != nil || snap == nil {
		report.Reason = label + ": thread not archived"
		return nil, sayErr(wordsNotSaved)
	}
	preview := cleanup.RunThread(ctx, ws, store, k)
	report = preview
	thread, found := reportThread(preview, k)
	if !found {
		return nil, sayErr(wordsNotSaved)
	}
	before := deletedCount(thread)
	outputs := map[string]any{"status": thread.Status, "deleted_count": 0, "archive_link": a.archiveURL(ws.ID, k)}
	switch thread.Status {
	case "cleaned":
		return outputs, nil
	case "deferred":
		outputs["status"] = "deferred"
		if _, at, ok := strings.Cut(thread.Reason, "eligible at "); ok {
			outputs["eligible"] = at
		}
		return outputs, nil
	case "dry-run":
	default:
		return nil, threadError(ws, thread)
	}
	if e := a.revalidateDeletion(ws); e != nil {
		report.Reason = label + ": not deleted: " + errText(e)
		return nil, e
	}
	if guard != nil {
		if e := guard(snap); e != nil {
			report.Reason = label + ": not deleted: " + errText(e)
			return nil, e
		}
	}
	token, _, e := a.Secrets.Get(ws.Cleanup.TokenEnv)
	if e != nil || token == "" {
		report.Reason = label + ": deletion credential missing"
		return nil, sayErr(wordsCredential)
	}
	driver, e := entry.Plugin.NewCleanupDriver(ctx, ws, pluginapi.Env{Credentials: pluginapi.Credentials{"cleanup_token": token, "bot_token": entry.Credentials["bot_token"]}, HTTP: a.opts.HTTP})
	if e != nil {
		report.Reason = label + ": deletion credential invalid"
		return nil, sayErr(wordsCredential)
	}
	var refused error
	var perDelete func() error
	if admit != nil {
		perDelete = func() error {
			if e := admit(); e != nil {
				refused = e
				return e
			}
			return nil
		}
	}
	report = cleanup.ApplyBoundThread(ctx, ws, store, driver, k, preview, perDelete, func(progress cleanup.Report) {
		b, _ := json.Marshal(progress)
		_, _ = a.db.Exec("UPDATE cleanup_runs SET report=? WHERE id=?", string(b), runID)
	})
	if a.Manager.Search != nil {
		_ = a.Manager.Search.Sync(a.ctx, ws.ID, k)
	}
	thread, found = reportThread(report, k)
	if refused != nil {
		report.Reason = label + ": stopped: " + errText(refused)
		return nil, stoppedDeleting(refused, deletedCount(thread)-before)
	}
	if !found {
		return nil, sayErr("Not deleted: ChatKeeper could not tell what happened to this thread. Open " + pageActivity + " to see.")
	}
	if thread.Status == "kept" {
		return nil, &errKept{reason: pluginapi.Redact(thread.Reason)}
	}
	if thread.Status != "deleted" && thread.Status != "cleaned" {
		return nil, threadError(ws, thread)
	}
	outputs["status"] = thread.Status
	outputs["deleted_count"] = deletedCount(thread) - before
	return outputs, nil
}

// stoppedDeleting says, in a plain sentence, why a deletion stopped part way
// and how far it got: the messages not yet deleted stay.
func stoppedDeleting(why error, deleted int) error {
	if deleted <= 0 {
		return why
	}
	reason := plainStepError(why).Error()
	if errors.Is(why, errWorkflowChanged) {
		reason = "The Delete settings changed. Run the workflow again."
	}
	return sayErr(fmt.Sprintf("ChatKeeper stopped deleting: %d message(s) were already deleted and the rest stay. %s", deleted, reason))
}

// errKept: nothing was deleted because not every message of the thread can
// be deleted with the current access; the thread stays whole.
type errKept struct{ reason string }

func (e *errKept) Error() string { return "not deleted: " + e.reason }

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

func threadError(ws pluginapi.Workspace, t cleanup.Thread) error {
	return sayErr(wordsKept(ws, pluginapi.Redact(t.Reason)))
}

const maxSearchResults = 20

// searchFetch is how many hits a search step reads before access filtering.
const searchFetch = 100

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
		return pluginapi.ActionResult{}, sayErr("No search words were given. Enter words to search for in the step.")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 5
	}
	limit = min(limit, maxSearchResults)
	if a.Manager.Search == nil {
		return pluginapi.ActionResult{}, sayErr("Search is not available right now. Open " + pageHome + " to see why.")
	}
	if req.Access == nil {
		return pluginapi.ActionResult{}, errAccessUnknown
	}
	if req.VerifiedActor == "" {
		return pluginapi.ActionResult{}, confirmReader(req, "let this workflow search ChatKeeper's archive of the conversations you are a member of")
	}
	// Fetch extra hits: results outside the channels the caller may read are
	// dropped below, never returned.
	page, e := a.Manager.Search.Search(ctx, search.Query{Q: q, Text: true, Workspace: entry.Workspace.ID, Limit: searchFetch})
	if errors.Is(e, search.ErrNoWords) {
		return pluginapi.ActionResult{}, sayErr("There is nothing to search for: the search words have no letters or numbers. Enter words to search for in the step.")
	}
	if errors.Is(e, search.ErrQuery) {
		return pluginapi.ActionResult{}, sayErr("ChatKeeper could not read that search. Try simpler words.")
	}
	if e != nil {
		return pluginapi.ActionResult{}, sayErr("Search is not available right now. Run the workflow again in a minute.")
	}
	// Searching takes time: membership is asked of the platform now, after
	// it, never a remembered answer.
	lines, results := []string{}, []searchResult{}
	access := newChannelAccess(entry.Workspace, req)
	access.fresh = true
	for _, hit := range page.Results {
		if len(results) >= limit {
			break
		}
		if ok, e := access.readable(ctx, hit.Channel); e != nil {
			return pluginapi.ActionResult{}, errAccessUnknown
		} else if !ok {
			continue
		}
		i := len(results)
		r := searchResult{Title: firstLine(hit.Snippet), Snippet: hit.Snippet, Channel: hit.Channel, RootTS: hit.RootTS, ArchiveLink: a.archiveURL(entry.Workspace.ID, pluginapi.Key{Channel: hit.Channel, RootTS: hit.RootTS})}
		line := fmt.Sprintf("%d. %s %s", i+1, r.Title, r.ArchiveLink)
		lines, results = append(lines, line), append(results, r)
	}
	// Asking takes time too: snippets leave only while steps still run and
	// every channel they come from is still captured.
	cur, e := a.stepEntry(entry.Workspace.ID)
	if e != nil {
		return pluginapi.ActionResult{}, e
	}
	for _, r := range results {
		if !configured(cur.Workspace, r.Channel) {
			return pluginapi.ActionResult{}, sayErr("ChatKeeper's settings changed while it searched. Run the workflow again.")
		}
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

// archiveURL links to the thread in this ChatKeeper's viewer: under the
// configured public URL when there is one, otherwise at the address the
// listener is bound to (the configured address while that is unknown).
func (a *App) archiveURL(id string, k pluginapi.Key) string {
	path := "/view/" + url.PathEscape(id) + "/" + url.PathEscape(k.Channel) + "/" + url.PathEscape(k.RootTS)
	host, port := a.opts.Host, "8787"
	if cfg, e := config.Load(a.opts.Config, false); e == nil {
		if cfg.PublicURL != "" {
			return cfg.PublicURL + path
		}
		host, port = cfg.Host, strconv.Itoa(cfg.Port)
	}
	// The listener's own address wins: --bind may differ from the config.
	if h, p, e := net.SplitHostPort(a.opts.Address); e == nil {
		host, port = h, p
	}
	// A listener on every interface is reachable on this computer.
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	scheme := "http"
	if a.opts.SecureCookies {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(host, port) + path
}
