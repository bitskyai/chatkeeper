package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/internal/cleanup"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/internal/export"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// The built-in workflow (docs/design/static-workflow.md) runs a fixed
// sequence after the trigger archives a thread: archive (always), save a
// thread file, notify, delete from the source. It shares saveThreadFile and
// deleteArchivedThread with the workflow-builder actions, so both modes apply
// the same code and gates.

const (
	stepSave   = "save_file"
	stepNotify = "notify"
	stepDelete = "delete"
)

// skippedBefore marks a step turned on after the thread was archived.
const skippedBefore = "archived before this step was turned on"

// builtinSteps is the fixed order after the archive step.
var builtinSteps = []string{stepSave, stepNotify, stepDelete}

// Step statuses.
const (
	statusPending   = "pending"
	statusDone      = "done"
	statusFailed    = "failed"
	statusSkipped   = "skipped"
	statusWaiting   = "waiting"
	statusScheduled = "scheduled"
	// statusHeld is a due delete paused by the brake.
	statusHeld = "held"
)

// builtinTick is how often due deletes and retries are checked.
var builtinTick = 30 * time.Second

// builtinBackoff is the wait before each retry; after the last, a failed
// step waits for the trigger to be removed and added again.
var builtinBackoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

const builtinQueueSize = 256

type builtinItem struct {
	ws string
	k  pluginapi.Key
}

// builtinRunner queues archived threads for the built-in workflow. One
// worker processes them in order; mu also serialises archive moves.
type builtinRunner struct {
	queue  chan builtinItem
	mu     sync.Mutex
	qmu    sync.Mutex
	queued map[builtinItem]bool
	// now is replaceable in tests.
	now func() time.Time
	// afterSnapshot, when set (tests), runs right after a worker read the
	// thread's archive.
	afterSnapshot func(pluginapi.Key)
}

func newBuiltinRunner() *builtinRunner {
	return &builtinRunner{queue: make(chan builtinItem, builtinQueueSize), queued: map[builtinItem]bool{}, now: time.Now}
}

// enqueue never blocks: it runs on the capture goroutine. A full queue drops
// the item; the next archive save of that thread (every poll refreshes
// archived threads) or the timer brings it back.
func (b *builtinRunner) enqueue(it builtinItem) {
	b.qmu.Lock()
	defer b.qmu.Unlock()
	if b.queued[it] {
		return
	}
	select {
	case b.queue <- it:
		b.queued[it] = true
	default:
		slog.Warn("built-in workflow queue full; thread retried on its next refresh", "workspace", it.ws)
	}
}

func (b *builtinRunner) take(it builtinItem) {
	b.qmu.Lock()
	delete(b.queued, it)
	b.qmu.Unlock()
}

type stepState struct {
	Status   string `json:"status"`
	Attempts int    `json:"attempts,omitempty"`
	Error    string `json:"error,omitempty"`
	Due      int64  `json:"due,omitempty"`
	// Final marks a failure that waits for the trigger to be re-added.
	Final   bool   `json:"final,omitempty"`
	Proof   string `json:"proof,omitempty"`
	Path    string `json:"path,omitempty"`
	Deleted int    `json:"deleted,omitempty"`
	At      int64  `json:"at,omitempty"`
	// Marked: the undo-window marker reaction is on the thread.
	Marked bool `json:"marked,omitempty"`
	// Released: a person let this delete through the brake.
	Released bool `json:"released,omitempty"`
	// Epoch is the delete epoch the delete was scheduled under (or carried
	// into); it only runs in that epoch.
	Epoch string `json:"epoch,omitempty"`
	// Rule is the delete rule (deleteRule, as JSON) of Epoch.
	Rule string `json:"rule,omitempty"`
	// Passed is the epoch whose gates this delete had passed when a newer
	// epoch started (startEpochLocked); Carry is the epoch it was carried
	// into because the new rule still deletes it (carryPendingDeletes).
	Passed string `json:"passed,omitempty"`
	Carry  string `json:"carry,omitempty"`
}

type runState struct {
	Steps       map[string]*stepState `json:"steps"`
	TriggerGone bool                  `json:"trigger_gone,omitempty"`
}

func (r *runState) step(name string) *stepState {
	if r.Steps[name] == nil {
		r.Steps[name] = &stepState{Status: statusPending}
	}
	return r.Steps[name]
}

// due is the earliest time a step needs the worker again (0: none).
func (r *runState) due() int64 {
	var d int64
	for _, s := range r.Steps {
		if s.Due > 0 && (d == 0 || s.Due < d) {
			d = s.Due
		}
	}
	return d
}

func (a *App) loadRun(ws string, k pluginapi.Key) (*runState, error) {
	var raw string
	e := a.db.QueryRow("SELECT state FROM builtin_workflow_runs WHERE workspace=? AND channel=? AND root=?", ws, k.Channel, k.RootTS).Scan(&raw)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	r := &runState{}
	if json.Unmarshal([]byte(raw), r) != nil {
		return nil, errors.New("invalid workflow run state")
	}
	if r.Steps == nil {
		r.Steps = map[string]*stepState{}
	}
	return r, nil
}

func (a *App) saveRun(ws string, k pluginapi.Key, r *runState, now time.Time) error {
	return a.saveRunTx(ws, k, r, now, nil)
}

// saveRunTx saves r and, when dropBaseline is set, removes k's baseline row
// at that generation in the same transaction: the baseline is only
// forgotten once the run state that acts on it (a kept delete above all) is
// stored, and only if no newer archive refreshed it meanwhile.
func (a *App) saveRunTx(ws string, k pluginapi.Key, r *runState, now time.Time, dropBaseline *int64) error {
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer func() { _ = tx.Rollback() }()
	if _, e = tx.Exec("INSERT INTO builtin_workflow_runs(workspace,channel,root,state,due,created,updated) VALUES(?,?,?,?,?,?,?) ON CONFLICT(workspace,channel,root) DO UPDATE SET state=excluded.state,due=excluded.due,updated=excluded.updated", ws, k.Channel, k.RootTS, string(b), r.due(), now.Unix(), now.Unix()); e != nil {
		return e
	}
	if dropBaseline != nil {
		if e = consumeBaselineTx(tx, ws, k, *dropBaseline); e != nil {
			return e
		}
	}
	return tx.Commit()
}

// stepEnabled reports which optional steps run for ws.
func stepEnabled(ws pluginapi.Workspace, step string) bool {
	if !ws.Builtin() {
		return false
	}
	switch step {
	case stepSave:
		return ws.Workflow.SaveFile.Enabled
	case stepNotify:
		return ws.Workflow.Notify.Enabled
	case stepDelete:
		return ws.Workflow.Delete.Enabled
	}
	return false
}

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
	// With Delete off, every pending delete is called off. One pending from
	// an older epoch is carried into the current one when the new rule
	// still deletes it, and called off with the reason otherwise.
	switch {
	case !on:
		if e := a.cancelPendingDeletes(ctx, entry, "", false, keptOff); e != nil {
			return e
		}
	case a.sweptEpoch[ws.ID] != ep.id:
		if e := a.carryPendingDeletes(ctx, entry, ep); e != nil {
			return e
		}
		a.sweptEpoch[ws.ID] = ep.id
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
			if s := r.Steps[step]; s == nil || s.Status != statusDone {
				r.Steps[step] = &stepState{Status: statusSkipped, Error: skippedBefore, At: now.Unix()}
			}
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
	q := "SELECT channel,root FROM builtin_workflow_runs WHERE workspace=? AND (" + pendingDelete + " OR coalesce(json_extract(state,'$.steps.delete.marked'),0)<>0)"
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
		if s.Status == statusScheduled || s.Status == statusHeld || s.Status == statusFailed && !s.Final {
			*s = stepState{Status: statusSkipped, Error: reason, At: now.Unix()}
		}
		if e := a.saveRun(wid, k, run, now); e != nil {
			return e
		}
		logStep(wid, k, stepDelete, s)
	}
	return nil
}

// carryPendingDeletes looks at every delete pending under an older epoch
// than ep. One the new rule still deletes keeps its due time (and marker)
// and runs under ep; any other is kept, saying why. The caller holds
// builtin.mu.
func (a *App) carryPendingDeletes(ctx context.Context, entry config.Entry, ep epochState) error {
	wid := entry.Workspace.ID
	rows, e := a.db.Query(`SELECT channel,root FROM builtin_workflow_runs WHERE workspace=? AND (`+pendingDelete+` OR coalesce(json_extract(state,'$.steps.delete.marked'),0)<>0)
		AND coalesce(json_extract(state,'$.steps.delete.epoch'),'')<>?`, wid, ep.id)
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
		pending := s.Status == statusScheduled || s.Status == statusHeld || s.Status == statusFailed && !s.Final
		reason := keptRule
		if pending {
			reason = a.stillDeletes(ctx, entry, k, s)
		}
		if reason == "" {
			s.Epoch, s.Carry, s.Passed, s.Rule = ep.id, ep.id, "", deleteRuleJSON(entry.Workspace)
			slog.Info("delete rule changed; the new rule still deletes this thread", "workspace", wid, "channel", k.Channel, "root", k.RootTS)
		} else {
			a.setMarker(ctx, entry, k, s, false)
			if pending {
				*s = stepState{Status: statusSkipped, Error: reason, At: now.Unix()}
			}
		}
		if e := a.saveRun(wid, k, run, now); e != nil {
			return e
		}
		logStep(wid, k, stepDelete, s)
	}
	return nil
}

// stillDeletes reports why entry's rule no longer deletes the thread whose
// delete s was pending under an older rule, or "" when it still does: Delete
// is on (the caller checked), the channel is still included, the archive
// and delete reactions still include the ones it was approved with, and the
// archived thread still matches the trigger and carries an owner's approval
// under the new rule. A delete that had not passed the older epoch's gates,
// or whose older rule is unknown, is kept.
func (a *App) stillDeletes(ctx context.Context, entry config.Entry, k pluginapi.Key, s *stepState) string {
	var old deleteRule
	if s.Passed == "" || s.Passed != s.Epoch || s.Rule == "" || json.Unmarshal([]byte(s.Rule), &old) != nil {
		return keptRule
	}
	ws := entry.Workspace
	cur := deleteRuleOf(ws)
	switch {
	case !cur.Auto && !slices.Contains(cur.Channels, k.Channel):
		return keptChannel
	case !covers(cur.Trigger.Reactions, old.Trigger.Reactions):
		return keptArchiveEmoji
	case !covers(cur.Approval.Reactions, old.Approval.Reactions):
		return keptDeleteEmoji
	}
	snap, e := readSnapshot(ctx, ws, k)
	if e != nil || snap == nil || len(snap.Messages) == 0 {
		return keptRule
	}
	if !threadMatches(entry, snap.Messages) {
		return keptArchiveRule
	}
	if !approved(ws, snap.Messages) {
		return keptApprovalGone
	}
	return ""
}

// covers reports whether every reaction of old is also in cur.
func covers(cur, old []string) bool {
	for _, r := range old {
		if !slices.Contains(cur, r) {
			return false
		}
	}
	return true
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

func (a *App) runBuiltin(ctx context.Context) {
	ticker := time.NewTicker(builtinTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case it := <-a.builtin.queue:
			a.builtin.take(it)
			a.builtinProcess(ctx, it)
		case <-ticker.C:
			a.builtinDue(ctx)
		}
	}
}

// builtinDue processes runs whose delete or retry time has come.
func (a *App) builtinDue(ctx context.Context) {
	rows, e := a.db.Query("SELECT workspace,channel,root FROM builtin_workflow_runs WHERE due>0 AND due<=? ORDER BY due LIMIT 50", a.builtin.now().Unix())
	if e != nil {
		return
	}
	items := []builtinItem{}
	for rows.Next() {
		var it builtinItem
		if rows.Scan(&it.ws, &it.k.Channel, &it.k.RootTS) == nil {
			items = append(items, it)
		}
	}
	_ = rows.Close()
	for _, it := range items {
		if ctx.Err() != nil {
			return
		}
		a.builtinProcess(ctx, it)
	}
}

func anyStep(ws pluginapi.Workspace) bool {
	for _, s := range builtinSteps {
		if stepEnabled(ws, s) {
			return true
		}
	}
	return false
}

// rootMatches applies the trigger rule to a stored root, normalized like the
// live session when the plugin can.
func rootMatches(entry config.Entry, m pluginapi.Message) bool {
	ts, _ := m["ts"].(string)
	thread, _ := m["thread_ts"].(string)
	root := pluginapi.Root{TS: ts, ThreadTS: thread}
	if rr, ok := entry.Plugin.Content().(pluginapi.RootReactions); ok {
		root.Reactions = rr.RootReactions(m)
	} else {
		raw, _ := json.Marshal(m["reactions"])
		var rs []struct {
			Name  string   `json:"name"`
			Users []string `json:"users"`
			Count int      `json:"count"`
		}
		_ = json.Unmarshal(raw, &rs)
		for _, r := range rs {
			root.Reactions = append(root.Reactions, pluginapi.Reaction{Name: r.Name, Users: r.Users, Count: max(r.Count, len(r.Users))})
		}
	}
	ok, e := core.Matches(entry.Workspace.Trigger, root)
	return ok && e == nil
}

// threadMatches applies the trigger rule to the stored thread: to its root,
// and to every reply when the Delete step counts reactions anywhere in the
// thread (live capture archives on reply reactions; polling sees only the
// root, see pluginapi.TriggerScope).
func threadMatches(entry config.Entry, msgs []pluginapi.Message) bool {
	if len(msgs) == 0 {
		return false
	}
	if rootMatches(entry, msgs[0]) {
		return true
	}
	if !entry.Workspace.Workflow.Delete.InThread {
		return false
	}
	ts, _ := msgs[0]["ts"].(string)
	for _, m := range msgs[1:] {
		reply := pluginapi.Message{}
		for k, v := range m {
			reply[k] = v
		}
		reply["ts"], reply["thread_ts"] = ts, ts
		if rootMatches(entry, reply) {
			return true
		}
	}
	return false
}

// approved reports whether a cleanup owner's delete-approval reaction is on
// the stored thread (its root, or any message when the Delete step allows).
// The platform attests who reacted.
func approved(ws pluginapi.Workspace, msgs []pluginapi.Message) bool {
	t := ws.CleanupApproval()
	return t.Who == "owner" && len(t.Reactions) > 0 && len(t.Owners) > 0 && cleanup.ThreadApproved(ws, msgs)
}

// contentDigest identifies a thread file's content apart from its export
// time, so the same content is never written twice.
func contentDigest(t export.Thread, format string) string {
	t.ExportedAt = ""
	render := map[string]func(export.Thread) string{pluginapi.FormatJSON: export.Thread.JSON, pluginapi.FormatMarkdown: export.Thread.Markdown, pluginapi.FormatText: export.Thread.Text}[format]
	if render == nil {
		render = export.Thread.JSON
	}
	h := sha256.Sum256([]byte(render(t)))
	return hex.EncodeToString(h[:])
}

func readSnapshot(ctx context.Context, ws pluginapi.Workspace, k pluginapi.Key) (*pluginapi.Snapshot, error) {
	store, e := storage.OpenReader(ws.Storage)
	if e != nil {
		return nil, e
	}
	defer store.Close()
	return store.Read(ctx, k)
}

// fail records a failed attempt and when to retry.
func fail(s *stepState, e error, now time.Time) {
	s.Status = statusFailed
	s.Error = errText(e)
	s.Attempts++
	s.At = now.Unix()
	if s.Attempts > len(builtinBackoff) {
		s.Final, s.Due = true, 0
		return
	}
	s.Due = now.Add(builtinBackoff[s.Attempts-1]).Unix()
}

// ready reports whether a pending or failed step may run now.
func ready(s *stepState, now time.Time) bool {
	switch s.Status {
	case statusPending:
		return true
	case statusFailed:
		return !s.Final && s.Due <= now.Unix()
	}
	return false
}

func logStep(ws string, k pluginapi.Key, step string, s *stepState) {
	slog.Info("built-in workflow step", "workspace", ws, "channel", k.Channel, "root", k.RootTS, "step", step, "status", s.Status, "error", s.Error)
}

// builtinProcess runs the workflow for one thread. It is idempotent: steps
// that are done are not repeated, except that a saved file is rewritten when
// the archive changed.
func (a *App) builtinProcess(ctx context.Context, it builtinItem) {
	a.builtin.mu.Lock()
	defer a.builtin.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	entry, ok := a.Manager.Entry(it.ws)
	if !ok {
		return
	}
	ws, k := entry.Workspace, it.k
	if e := a.builtinReconcile(ctx, entry); e != nil {
		slog.Warn("built-in workflow baseline failed", "workspace", ws.ID, "error", errText(e))
		return
	}
	if !anyStep(ws) {
		return
	}
	// Gate 8 (below) reads the baseline generation before the archive, so
	// it never consumes a row a newer archive refreshed.
	base, gen := false, int64(0)
	if stepEnabled(ws, stepDelete) {
		var e error
		if base, gen, e = a.baselineGen(ws.ID, k); e != nil {
			slog.Warn("delete baseline unreadable", "workspace", ws.ID, "error", errText(e))
			return
		}
	}
	snap, e := readSnapshot(ctx, ws, k)
	if a.builtin.afterSnapshot != nil {
		a.builtin.afterSnapshot(k)
	}
	if e != nil || snap == nil || len(snap.Messages) == 0 {
		return
	}
	run, e := a.loadRun(ws.ID, k)
	if e != nil {
		slog.Warn("built-in workflow state unreadable", "workspace", ws.ID, "error", errText(e))
		return
	}
	now := a.builtin.now()
	matched := threadMatches(entry, snap.Messages)
	created := run == nil
	// Every poll refreshes archived threads and comes here; save (and move
	// the run's "updated" time) only when a step actually changed.
	before, _ := json.Marshal(run)
	// Gate 8: a thread first archived from a channel not yet read under
	// the current rule, and already approved, was marked before delete was
	// turned on. Save it, never delete it (nor notify about it). The
	// baseline row goes only with the run state saved below, and stays
	// while the archive has gaps: a message read later may carry an old
	// reaction.
	// A delete carried into the current epoch was approved under the rule
	// before it: a re-archive from its (now unarmed) channel baselined it,
	// but the reaction did not predate Delete. The row stays, so the thread
	// is kept if its delete is scheduled again before the channel arms.
	carried := base && a.carriedNow(ws, run)
	kept := base && !carried && matched && approved(ws, snap.Messages)
	drop := base && !carried && (kept || len(snap.Manifest.Gaps) == 0)
	if kept {
		if run == nil {
			run = &runState{Steps: map[string]*stepState{}}
		}
		if d := run.Steps[stepDelete]; d == nil || d.Status != statusDone && d.Status != statusSkipped {
			if d != nil {
				a.setMarker(ctx, entry, k, d, false)
			}
			run.Steps[stepDelete] = &stepState{Status: statusSkipped, Error: keptBefore, At: now.Unix()}
			logStep(ws.ID, k, stepDelete, run.Steps[stepDelete])
		}
		if n := run.Steps[stepNotify]; n == nil || n.Status != statusDone {
			run.Steps[stepNotify] = &stepState{Status: statusSkipped, Error: keptBefore, At: now.Unix()}
		}
	}
	if run == nil || run.Steps[stepDelete] != nil && run.Steps[stepDelete].Status == statusDone {
		if run == nil && matched {
			run = &runState{Steps: map[string]*stepState{}}
		} else {
			// Nothing to do: nothing to keep either.
			if drop {
				_ = consumeBaselineTx(a.db, ws.ID, k, gen)
			}
			return
		}
	}
	defer func() {
		if after, _ := json.Marshal(run); !created && !drop && string(after) == string(before) {
			return
		}
		var dropGen *int64
		if drop {
			dropGen = &gen
		}
		if e := a.saveRunTx(ws.ID, k, run, now, dropGen); e != nil {
			slog.Warn("built-in workflow state not saved", "workspace", ws.ID, "error", errText(e))
		}
	}()
	if !matched {
		// The trigger reaction was removed: cancel a scheduled delete (undo).
		run.TriggerGone = true
		if d := run.Steps[stepDelete]; d != nil && (d.Status == statusScheduled || d.Status == statusWaiting || d.Status == statusHeld) {
			a.setMarker(ctx, entry, k, d, false)
			d.Status, d.Due, d.Error, d.Released = statusWaiting, 0, "archive reaction removed; delete cancelled", false
			logStep(ws.ID, k, stepDelete, d)
		}
		return
	}
	if run.TriggerGone {
		// Re-adding the trigger retries failed steps.
		run.TriggerGone = false
		for _, s := range run.Steps {
			if s.Status == statusFailed {
				*s = stepState{Status: statusPending}
			}
		}
	}
	var thread *export.Thread
	build := func() (export.Thread, error) {
		if thread == nil {
			t, e := export.Build(ctx, ws.ID, snap, entry.Plugin.Content(), a.archiveURL(ws.ID, k), now)
			if e != nil {
				return export.Thread{}, errors.New("ChatKeeper could not read the archived thread")
			}
			thread = &t
		}
		return *thread, nil
	}
	// Each step runs only after the steps before it succeeded (or were
	// skipped): a failed save never leads to a delete.
	clear := true
	if stepEnabled(ws, stepSave) {
		s := run.step(stepSave)
		if s.Status == statusDone || ready(s, now) {
			if t, e := build(); e != nil {
				fail(s, e, now)
				logStep(ws.ID, k, stepSave, s)
			} else if digest := contentDigest(t, ws.Workflow.SaveFile.Format); s.Status != statusDone || s.Proof != digest {
				// First save, a retry, or the thread's content changed.
				if f, e := a.saveThreadFile(ws, t, ws.Workflow.SaveFile.Format, expandFolder(ws.Workflow.SaveFile.Folder, ws.ID, t), s.Path); e != nil {
					fail(s, e, now)
				} else {
					*s = stepState{Status: statusDone, Proof: digest, Path: f.Path, At: now.Unix()}
				}
				logStep(ws.ID, k, stepSave, s)
			}
		}
		clear = s.Status == statusDone || s.Status == statusSkipped
	}
	if stepEnabled(ws, stepNotify) {
		s := run.step(stepNotify)
		if clear && ready(s, now) {
			if e := a.notify(ctx, entry, k, run, build); e != nil {
				fail(s, e, now)
			} else {
				*s = stepState{Status: statusDone, At: now.Unix()}
			}
			logStep(ws.ID, k, stepNotify, s)
		}
		clear = clear && (s.Status == statusDone || s.Status == statusSkipped)
	}
	if stepEnabled(ws, stepDelete) {
		a.deleteStep(ctx, entry, k, run, snap, clear, now)
	}
}

func (a *App) notify(ctx context.Context, entry config.Entry, k pluginapi.Key, run *runState, build func() (export.Thread, error)) error {
	n, ok := entry.Plugin.(pluginapi.Notifier)
	if !ok {
		return errors.New("this platform cannot post notifications")
	}
	cfg := entry.Workspace.Workflow.Notify
	notice := pluginapi.Notice{Reaction: cfg.Reaction}
	if cfg.Reply {
		t, e := build()
		if e != nil {
			return e
		}
		text := "Archived by ChatKeeper"
		if s := run.Steps[stepSave]; s != nil && s.Status == statusDone && s.Path != "" {
			text += " · saved as " + filepath.Base(s.Path)
		}
		notice.Text = text + " · " + t.ArchiveLink
	}
	if notice.Reaction == "" && notice.Text == "" {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return n.Notify(c, entry.Workspace, pluginapi.Env{Credentials: entry.Credentials, HTTP: a.opts.HTTP}, k, notice)
}

// Reasons a due delete is called off without counting as a failure.
var (
	errDeleteCancelled = errors.New("reaction removed before the undo window ended; delete cancelled")
	errWorkflowChanged = errors.New("workflow settings changed before the delete ran; delete cancelled and checked again under the new settings")
)

// deleteStep waits for an owner's approval, holds the undo window, then
// deletes through every cleanup gate. Removing the approval (or trigger)
// reaction before the window ends cancels it; so does Keep. More than
// deleteBrakeLimit threads waiting at once pause every delete (the brake).
func (a *App) deleteStep(ctx context.Context, entry config.Entry, k pluginapi.Key, run *runState, snap *pluginapi.Snapshot, clear bool, now time.Time) {
	ws := entry.Workspace
	s := run.step(stepDelete)
	before := *s
	defer func() {
		if *s != before {
			logStep(ws.ID, k, stepDelete, s)
		}
	}()
	// off calls the delete off: the marker goes, the reason stays.
	off := func(status, reason string) {
		a.setMarker(ctx, entry, k, s, false)
		s.Status, s.Due, s.Error, s.Released = status, 0, reason, false
	}
	switch {
	case s.Status == statusSkipped || s.Status == statusDone:
		return
	case !clear:
		off(statusWaiting, "waiting for the earlier steps to succeed")
		return
	case !approved(ws, snap.Messages):
		off(statusWaiting, "waiting for a cleanup owner's delete-approval reaction")
		return
	case s.Status == statusWaiting || s.Status == statusPending:
		ep, on, e := a.syncEpoch(ws)
		if e == nil && !on {
			e = errWorkflowChanged
		}
		if e != nil {
			fail(s, e, now)
			return
		}
		s.Epoch, s.Rule, s.Passed, s.Carry = ep.id, deleteRuleJSON(ws), "", ""
		queued, e := a.queuedDeletes(ws.ID, k)
		if e != nil {
			fail(s, e, now)
			return
		}
		if tripped, _ := a.brake(ws.ID); tripped || queued+1 > deleteBrakeLimit {
			a.tripBrake(ws.ID, queued+1)
			s.Status, s.Due, s.Error = statusHeld, 0, heldReason
			return
		}
		s.Status, s.Due, s.Error = statusScheduled, now.Add(ws.Workflow.Delete.Undo).Unix(), ""
		if ws.Workflow.Delete.Undo > 0 {
			a.setMarker(ctx, entry, k, s, true)
			return
		}
	case s.Status == statusHeld:
		return
	case s.Status == statusScheduled && s.Due > now.Unix():
		return
	case s.Status == statusFailed && !ready(s, now):
		return
	}
	if tripped, _ := a.brake(ws.ID); tripped && !s.Released {
		s.Status, s.Due, s.Error = statusHeld, 0, heldReason
		return
	}
	// Due: refresh from the source and check the reactions again on the
	// fresh archive, so an undo made just now is honoured.
	if _, e := a.Manager.ArchiveNow(ctx, ws.ID, k); e != nil {
		a.deleteFailed(ctx, entry, k, s, e, now)
		return
	}
	fresh, e := readSnapshot(ctx, ws, k)
	if e != nil || fresh == nil || len(fresh.Messages) == 0 {
		a.deleteFailed(ctx, entry, k, s, errors.New("the archived thread could not be read"), now)
		return
	}
	if !threadMatches(entry, fresh.Messages) || !approved(ws, fresh.Messages) {
		off(statusWaiting, errDeleteCancelled.Error())
		return
	}
	// The guard runs with capture suspended, right before the deletion, on
	// the exact archive the deletion is bound to; deleteArchivedThread has
	// already called the delete off if any deletion setting changed since
	// this job started (revalidateDeletion). The saved file is brought up to
	// that archive first, so what is deleted is what was exported.
	guard := func(locked *pluginapi.Snapshot) error {
		cur, ok := a.Manager.Entry(ws.ID)
		if !ok {
			return errWorkflowChanged
		}
		if locked == nil || len(locked.Messages) == 0 || !threadMatches(cur, locked.Messages) || !approved(cur.Workspace, locked.Messages) {
			return errDeleteCancelled
		}
		// The due refresh above may have started a new epoch or put the
		// thread in the baseline: check again, under the epoch lock.
		if e := a.deleteAllowedNow(cur.Workspace, k, s.Epoch, s.Carry); e != nil {
			return e
		}
		if !stepEnabled(cur.Workspace, stepSave) {
			return nil
		}
		return a.saveExact(ctx, cur, k, run, locked, now)
	}
	out, e := a.deleteArchivedThread(ctx, entry, k, "Built-in workflow", guard)
	var kept *errKept
	switch {
	case errors.Is(e, errWorkflowChanged) && a.ruleMovedOn(ws, s):
		// The settings changed while this job ran: the delete stays
		// scheduled from the same moment (under a changed undo window, the
		// new one), and the next run checks it under the new settings
		// (carrying it into a new epoch when the new rule still deletes it).
		s.Status, s.Error = statusScheduled, ""
		if cur, ok := a.Manager.Entry(ws.ID); ok {
			s.Due += int64((cur.Workspace.Workflow.Delete.Undo - ws.Workflow.Delete.Undo) / time.Second)
			if s.Due > now.Unix() && cur.Workspace.Workflow.Delete.Undo > 0 {
				a.setMarker(ctx, cur, k, s, true)
			}
		}
		return
	case errors.Is(e, errDeleteCancelled) || errors.Is(e, errWorkflowChanged):
		off(statusWaiting, e.Error())
		return
	case errors.As(e, &kept):
		// All or nothing: the whole thread stays, with the reason.
		off(statusSkipped, kept.reason)
		s.At = now.Unix()
		return
	case e != nil:
		a.deleteFailed(ctx, entry, k, s, e, now)
		return
	}
	if out["status"] == "deferred" {
		due := now.Add(time.Hour)
		if at, ok := out["eligible"].(string); ok {
			if t, e := time.Parse(time.RFC3339, strings.TrimSpace(at)); e == nil {
				due = t
			}
		}
		s.Status, s.Due, s.Error = statusScheduled, due.Unix(), minAgeWait
		return
	}
	n, _ := out["deleted_count"].(int)
	*s = stepState{Status: statusDone, Deleted: n, At: now.Unix()}
}

// ruleMovedOn reports whether ws, the settings a delete job started with,
// are no longer current, or the delete epoch moved past s's: the next run
// checks the delete again under the current settings.
func (a *App) ruleMovedOn(ws pluginapi.Workspace, s *stepState) bool {
	cur, ok := a.Manager.Entry(ws.ID)
	if !ok || !stepEnabled(cur.Workspace, stepDelete) {
		return false
	}
	if !reflect.DeepEqual(deletionPolicyOf(cur.Workspace), deletionPolicyOf(ws)) {
		return true
	}
	ep, on, e := a.syncEpoch(cur.Workspace)
	return e == nil && on && ep.id != s.Epoch
}

// carriedNow reports whether run's delete was carried into the current
// epoch of ws.
func (a *App) carriedNow(ws pluginapi.Workspace, run *runState) bool {
	if run == nil {
		return false
	}
	d := run.Steps[stepDelete]
	if d == nil || d.Carry == "" || d.Carry != d.Epoch {
		return false
	}
	ep, on, e := a.syncEpoch(ws)
	return e == nil && on && ep.id == d.Carry
}

// deleteFailed records a failed delete; after the last retry the marker
// goes, since the thread stays until the reaction is added again.
func (a *App) deleteFailed(ctx context.Context, entry config.Entry, k pluginapi.Key, s *stepState, e error, now time.Time) {
	fail(s, e, now)
	if s.Final {
		a.setMarker(ctx, entry, k, s, false)
	}
}

// setMarker adds (on) or removes the Delete step's marker reaction on the
// thread's root. A marker that cannot be shown never blocks or causes a
// delete; it is logged.
func (a *App) setMarker(ctx context.Context, entry config.Entry, k pluginapi.Key, s *stepState, on bool) {
	marker := entry.Workspace.Workflow.Delete.Marker
	if marker == "" || s.Marked == on {
		return
	}
	n, ok := entry.Plugin.(pluginapi.Notifier)
	if !ok {
		return
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	e := n.Notify(c, entry.Workspace, pluginapi.Env{Credentials: entry.Credentials, HTTP: a.opts.HTTP}, k, pluginapi.Notice{Reaction: marker, Remove: !on})
	if e != nil {
		slog.Warn("delete marker not updated", "workspace", entry.Workspace.ID, "channel", k.Channel, "root", k.RootTS, "error", errText(e))
		if on {
			return
		}
	}
	s.Marked = on
}

// saveExact makes the saved thread file match snap: it rewrites the file
// when snap's content differs from the content last saved.
func (a *App) saveExact(ctx context.Context, entry config.Entry, k pluginapi.Key, run *runState, snap *pluginapi.Snapshot, now time.Time) error {
	ws := entry.Workspace
	s := run.step(stepSave)
	t, e := export.Build(ctx, ws.ID, snap, entry.Plugin.Content(), a.archiveURL(ws.ID, k), now)
	if e != nil {
		return errors.New("ChatKeeper could not read the archived thread to update the saved file; nothing deleted")
	}
	digest := contentDigest(t, ws.Workflow.SaveFile.Format)
	if s.Status == statusDone && s.Proof == digest {
		return nil
	}
	f, e := a.saveThreadFile(ws, t, ws.Workflow.SaveFile.Format, expandFolder(ws.Workflow.SaveFile.Folder, ws.ID, t), s.Path)
	if e != nil {
		return errors.New("the saved file could not be updated with the latest replies; nothing deleted")
	}
	*s = stepState{Status: statusDone, Proof: digest, Path: f.Path, At: now.Unix()}
	logStep(ws.ID, k, stepSave, s)
	return nil
}

// expandFolder fills a subfolder template and sanitises every segment.
func expandFolder(tmpl, workspace string, t export.Thread) string {
	if strings.TrimSpace(tmpl) == "" || !config.ValidFolderTemplate(tmpl) {
		return ""
	}
	day := ""
	if len(t.Messages) > 0 && len(t.Messages[0].Time) >= 10 {
		day = t.Messages[0].Time[:10]
	}
	yyyy, mm, dd := "undated", "undated", "undated"
	if parts := strings.Split(day, "-"); len(parts) == 3 {
		yyyy, mm, dd = parts[0], parts[1], parts[2]
	}
	r := strings.NewReplacer("{channel}", t.Channel, "{workspace}", workspace, "{yyyy}", yyyy, "{mm}", mm, "{dd}", dd)
	parts := []string{}
	for _, p := range strings.FieldsFunc(tmpl, func(r rune) bool { return r == '/' || r == '\\' }) {
		seg := fileSafe(r.Replace(p))
		if len(seg) > 80 {
			seg = seg[:80]
		}
		parts = append(parts, seg)
	}
	return filepath.Join(parts...)
}
