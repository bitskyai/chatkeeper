package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/bitskyai/chatkeeper/internal/core"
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
// the reaction predates the rule. Archives follow the trigger only, so a
// thread carrying just the approval is not archived by that scan: the scan
// reports it and it joins the baseline before the channel arms (with
// approvals anywhere in the thread, only a scan that read reply reactions
// arms). A thread the platform's own order proves was posted after the epoch
// began is the exception: it cannot carry an older reaction, so it never
// joins the baseline and is deleted as in an armed channel; one that may
// have been marked after the rule, without proof, waits for a person
// (delete_fresh.go). Installs that deleted before this gate existed start
// armed (migration 008) with no known capture view; the first
// capture view reported starts a fresh epoch for them (see deleteView).
//
// Brake. When more than deleteBrakeLimit threads are waiting to be deleted
// at once, deletes pause until a person chooses Delete them or Keep them all.

// deleteBrakeLimit is how many threads may wait for deletion at once.
var deleteBrakeLimit = 20

const (
	keptBefore = "kept: reacted before delete was turned on"
	keptAll    = "kept: you chose Keep them all"
	keptOne    = "kept: you chose to keep it"
	keptRule   = "kept: the delete rule or capture mode changed before it was deleted"
	keptOff    = "kept: Delete was turned off before it was deleted"
	// Why a delete pending under the rule before is not carried into the
	// new one (carryDecision).
	keptChannel       = "kept: this channel is no longer included in the rule"
	keptArchiveEmoji  = "kept: the archive reaction changed before it was deleted"
	keptArchiveRule   = "kept: the archive rule no longer matches it"
	keptDeleteEmoji   = "kept: the delete reaction changed before it was deleted"
	keptApprovalEarly = "kept: this reaction was made before its author was allowed to delete; a new reaction is needed"
	keptApprovalGone  = "kept: its delete approval no longer counts under the new rule"
	keptReply         = "kept: the delete reaction is on a reply, and replies no longer count"
	// Why a carried delete is kept at the last moment (carryLost).
	keptCarryGone  = "kept: the reaction that approved the delete was removed"
	keptCarryOther = "kept: the reaction that approved the delete was removed; a reaction that was there before the rule changed does not count"
	// minAgeWait marks a delete waiting for the legacy minimum age; those
	// are not part of the brake's queue.
	minAgeWait = "waiting for the cleanup minimum age"
	heldReason = "paused: too many threads are queued for deletion; choose Delete them or Keep them all"
)

// deleteRule is the rule that decides what may be deleted. Each epoch
// stores its rule (delete_epochs.rule), so the next rule change can tell
// whether both rules delete a thread that is waiting (delete_carry.go).
type deleteRule struct {
	Trigger, Approval pluginapi.Trigger
	InThread, Auto    bool
	Channels          []string
}

func deleteRuleOf(ws pluginapi.Workspace) deleteRule {
	return deleteRule{ws.Trigger, ws.CleanupApproval(), ws.Workflow.Delete.InThread, ws.AutoChannels, ws.Channels}
}

func deleteRuleJSON(ws pluginapi.Workspace) string {
	b, _ := json.Marshal(deleteRuleOf(ws))
	return string(b)
}

// epochSignature identifies the rule that decides what may be deleted.
func epochSignature(ws pluginapi.Workspace) string {
	h := sha256.Sum256([]byte(deleteRuleJSON(ws)))
	return hex.EncodeToString(h[:])
}

// epochState is the stored delete epoch of a workspace. id changes with
// every new epoch, so a delete scheduled under an older one is recognised;
// view is the capture view (core.ViewRoots or core.ViewThreads) channels were
// armed under.
type epochState struct {
	id, view string
	all      bool
}

func newEpochID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// startEpochLocked starts a new epoch for ws: every channel is unarmed and
// the newest messages read under the epoch before are forgotten
// (delete_fresh.go). In
// the same transaction every delete pending under the epoch before it is
// either carried into the new one on its original authorization or kept
// with the reason (carryTx), and carry records of older epochs go. A crash
// leaves the old epoch or the complete new one.
func (a *App) startEpochLocked(ws pluginapi.Workspace, sig, view string) (epochState, error) {
	ep := epochState{id: newEpochID(), view: view}
	now := a.builtin.now().Unix()
	tx, e := a.db.Begin()
	if e != nil {
		return epochState{}, e
	}
	defer func() { _ = tx.Rollback() }()
	var old epochState
	var oldRule string
	switch e := tx.QueryRow("SELECT id, all_armed, view, rule FROM delete_epochs WHERE workspace=?", ws.ID).Scan(&old.id, &old.all, &old.view, &oldRule); {
	case e == nil:
		if e := a.carryTx(tx, ws, old, oldRule, ep, now); e != nil {
			return epochState{}, e
		}
	case !errors.Is(e, sql.ErrNoRows):
		return epochState{}, e
	}
	// After the records were read as evidence: none of an older epoch stays.
	if _, e = tx.Exec("DELETE FROM delete_carried WHERE workspace=? AND epoch<>?", ws.ID, ep.id); e != nil {
		return epochState{}, e
	}
	for _, table := range []string{"delete_armed", "delete_heads"} {
		if _, e = tx.Exec("DELETE FROM "+table+" WHERE workspace=?", ws.ID); e != nil {
			return epochState{}, e
		}
	}
	if _, e = tx.Exec(`INSERT INTO delete_epochs(workspace,signature,since,all_armed,id,view,rule) VALUES(?,?,?,0,?,?,?)
		ON CONFLICT(workspace) DO UPDATE SET signature=excluded.signature, since=excluded.since, all_armed=0, id=excluded.id, view=excluded.view, rule=excluded.rule`,
		ws.ID, sig, now, ep.id, view, deleteRuleJSON(ws)); e != nil {
		return epochState{}, e
	}
	return ep, tx.Commit()
}

// forgetEpochLocked drops the workspace's epoch, its armed channels and its
// carry records: nothing is carried across Delete being off.
func (a *App) forgetEpochLocked(wid string) error {
	for _, table := range []string{"delete_epochs", "delete_armed", "delete_carried", "delete_heads"} {
		if _, e := a.db.Exec("DELETE FROM "+table+" WHERE workspace=?", wid); e != nil {
			return e
		}
	}
	return nil
}

// syncEpochLocked makes the stored epoch match ws and returns it. on is
// false when Delete is off (the epoch is dropped). The caller holds epochMu.
func (a *App) syncEpochLocked(ws pluginapi.Workspace) (ep epochState, on bool, err error) {
	if !stepEnabled(ws, stepDelete) {
		return ep, false, a.forgetEpochLocked(ws.ID)
	}
	sig := epochSignature(ws)
	var cur string
	e := a.db.QueryRow("SELECT signature, all_armed, id, view FROM delete_epochs WHERE workspace=?", ws.ID).Scan(&cur, &ep.all, &ep.id, &ep.view)
	switch {
	case errors.Is(e, sql.ErrNoRows):
		ep, e = a.startEpochLocked(ws, sig, "")
		if e == nil {
			slog.Info("delete turned on; threads marked earlier are kept", "workspace", ws.ID)
		}
		return ep, e == nil, e
	case e != nil:
		return ep, false, e
	case cur == "":
		// Deleting before upgrade: adopt the current rule, stay armed.
		_, e = a.db.Exec("UPDATE delete_epochs SET signature=? WHERE workspace=?", sig, ws.ID)
		return ep, e == nil, e
	case cur != sig:
		ep, e = a.startEpochLocked(ws, sig, ep.view)
		if e == nil {
			slog.Info("delete rule changed; only waiting deletes both rules approve stay", "workspace", ws.ID)
		}
		return ep, e == nil, e
	}
	return ep, true, nil
}

// dropEpoch forgets the workspace's delete epoch and every armed channel,
// so the next rule that deletes starts a new one with nothing armed.
func (a *App) dropEpoch(wid string) {
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	if e := a.forgetEpochLocked(wid); e != nil {
		slog.Warn("delete epoch not reset", "workspace", wid, "error", errText(e))
	}
}

func (a *App) syncEpoch(ws pluginapi.Workspace) (epochState, bool, error) {
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	return a.syncEpochLocked(ws)
}

// deleteArchived runs on the capture goroutine after every archive save,
// before the thread is queued: a thread from an unarmed channel joins the
// baseline. It never blocks on the workflow worker.
func (a *App) deleteArchived(wid string, k pluginapi.Key) {
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		return
	}
	// For the threads posted from now on: this one already exists.
	a.readHead(wid, k.Channel)
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	// A new archive of a baselined thread makes every worker that read an
	// older one unable to consume the row (consumeBaselineTx).
	if _, e := a.db.Exec("UPDATE delete_baseline SET gen=gen+1 WHERE workspace=? AND channel=? AND root=?", wid, k.Channel, k.RootTS); e != nil {
		slog.Warn("delete baseline not refreshed", "workspace", wid, "error", errText(e))
	}
	ep, on, e := a.syncEpochLocked(entry.Workspace)
	if e != nil {
		slog.Warn("delete baseline unavailable", "workspace", wid, "error", errText(e))
		return
	}
	if on {
		if e := a.renewCarryReaction(entry.Workspace, k); e != nil {
			slog.Warn("delete approval renewal unavailable", "workspace", wid, "error", errText(e))
			return
		}
	}
	if !on || ep.all {
		return
	}
	if armed, e := a.armedLocked(wid, k.Channel); e == nil && armed {
		return
	}
	// A terminal failure is not pending and must keep its reason and attempt
	// count across rule changes. Re-baselining it would let Gate 8 replace
	// that failure with a generic keep. It cannot retry without a new reaction
	// or an explicit action, which still goes through the other safety gates.
	if final, e := a.finalDelete(wid, k); e != nil || final {
		return
	}
	// A thread carried into this epoch is not "approved before the rule".
	if rec, e := a.carryFor(wid, k, ep.id); e != nil || rec != nil {
		return
	}
	// Nor is a thread posted after the rule: it has no older reaction.
	if a.newThread(wid, k) {
		return
	}
	if _, e = a.db.Exec("INSERT OR IGNORE INTO delete_baseline(workspace,channel,root,at) VALUES(?,?,?,?)", wid, k.Channel, k.RootTS, a.builtin.now().Unix()); e != nil {
		slog.Warn("delete baseline not recorded", "workspace", wid, "error", errText(e))
	}
}

// anyArmedLocked reports whether ep has armed any channel.
func (a *App) anyArmedLocked(wid string, ep epochState) (bool, error) {
	if ep.all {
		return true, nil
	}
	var n int
	e := a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace=?", wid).Scan(&n)
	return n > 0, e
}

func (a *App) armedLocked(wid, channel string) (bool, error) {
	var n int
	e := a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace=? AND channel=?", wid, channel).Scan(&n)
	return n > 0, e
}

// Capture views and arming. A scan can only tell old reactions from new ones
// among the reactions it can see. Polling (core.ViewRoots) sees reactions on
// first messages only; live events (core.ViewThreads) also archive threads
// on reactions to replies. When the Delete step counts reactions anywhere in
// the thread (in_thread), a channel armed by a polling scan never had its
// replies' reactions looked at, so switching to live events would let a
// reply reaction made before Delete was turned on delete an old thread.
// Reaction timestamps are not available from every platform, so instead the
// epoch is tied to the view its channels were armed under: when the view
// changes, a new epoch starts, every channel is unarmed, and the next
// complete scan under the new view baselines every thread it archives
// (deleteView runs before that scan archives anything). An epoch whose view
// is unknown (none reported yet, or stored before views were recorded) is
// never adopted while anything is armed: its channels may have been armed
// under either view, so it starts afresh too.

// deleteView runs on the capture goroutine when a runtime starts and before
// each scan, with the view that runtime captures under.
func (a *App) deleteView(ws pluginapi.Workspace, view string) {
	cur, ok := a.Manager.Entry(ws.ID)
	if !ok || epochSignature(ws) != epochSignature(cur.Workspace) {
		return
	}
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	ep, on, e := a.syncEpochLocked(cur.Workspace)
	if e != nil || !on || ep.view == view {
		return
	}
	var keep bool
	if keep, e = a.keepArmingLocked(ws.ID, ep, cur.Workspace); e != nil {
		slog.Warn("delete capture view not recorded", "workspace", ws.ID, "error", errText(e))
		return
	}
	if keep {
		_, e = a.db.Exec("UPDATE delete_epochs SET view=? WHERE workspace=?", view, ws.ID)
	} else {
		_, e = a.startEpochLocked(cur.Workspace, epochSignature(cur.Workspace), view)
		if e == nil {
			slog.Info("capture mode changed; only waiting deletes approved on the first message stay", "workspace", ws.ID, "view", view)
		}
	}
	if e != nil {
		slog.Warn("delete capture view not recorded", "workspace", ws.ID, "error", errText(e))
	}
}

// keepArmingLocked reports whether ep may take another capture view and
// keep its arming: its view is known and only first-message reactions
// count, which every view sees; or its view is unknown and nothing is armed
// yet, so recording the view is the same as a fresh epoch. An unknown view
// with armed channels is never adopted.
func (a *App) keepArmingLocked(wid string, ep epochState, ws pluginapi.Workspace) (bool, error) {
	if ep.view != "" {
		return !ws.Workflow.Delete.InThread, nil
	}
	armed, e := a.anyArmedLocked(wid, ep)
	return e == nil && !armed, e
}

// deleteUnbaselined reports whether channel is not armed under the current
// rule: its next complete scan still baselines what it sees.
func (a *App) deleteUnbaselined(ws pluginapi.Workspace, channel string) bool {
	cur, ok := a.Manager.Entry(ws.ID)
	if !ok || epochSignature(ws) != epochSignature(cur.Workspace) {
		return false
	}
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	ep, on, e := a.syncEpochLocked(cur.Workspace)
	if e != nil || !on || ep.all {
		return false
	}
	armed, e := a.armedLocked(ws.ID, channel)
	return e == nil && !armed
}

// deleteScanned arms channel once capture under the current rule and view
// read it completely; "" arms every channel. A runtime still running an
// older rule, or another view, arms nothing. Before a channel arms, every
// thread the scan saw approved joins the baseline: archives only follow
// the trigger, so a thread approved before Delete was turned on and
// triggered later would otherwise delete on that old approval. When
// approvals anywhere in the thread count, a scan that did not read reply
// reactions arms nothing.
func (a *App) deleteScanned(ws pluginapi.Workspace, channel, view string, scan core.Scan) {
	cur, ok := a.Manager.Entry(ws.ID)
	if !ok || epochSignature(ws) != epochSignature(cur.Workspace) {
		return
	}
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	ep, on, e := a.syncEpochLocked(cur.Workspace)
	if e != nil || !on {
		return
	}
	if ep.view != view {
		keep, e := a.keepArmingLocked(ws.ID, ep, cur.Workspace)
		switch {
		case e != nil:
			return
		case keep:
			if _, e = a.db.Exec("UPDATE delete_epochs SET view=? WHERE workspace=?", view, ws.ID); e != nil {
				return
			}
		case ep.view == "":
			// Armed under an unknown view: this scan baselined nothing, so
			// it arms nothing either; the next one, under a fresh epoch,
			// does.
			if _, e = a.startEpochLocked(cur.Workspace, epochSignature(cur.Workspace), view); e == nil {
				slog.Info("capture mode unknown; threads marked earlier are kept", "workspace", ws.ID, "view", view)
			}
			return
		default:
			return
		}
	}
	if ep.all {
		return
	}
	if channel == "" {
		_, e = a.db.Exec("UPDATE delete_epochs SET all_armed=1 WHERE workspace=?", ws.ID)
	} else {
		var armed bool
		if armed, e = a.armedLocked(ws.ID, channel); e != nil || armed {
			return
		}
		if cur.Workspace.ApprovalInThread() && !scan.RepliesRead {
			return
		}
		if e = a.baselineApprovedLocked(ws.ID, channel, ep.id, scan.Approved); e != nil {
			slog.Warn("delete baseline not recorded; channel stays unarmed", "workspace", ws.ID, "error", errText(e))
			return
		}
		_, e = a.db.Exec("INSERT OR IGNORE INTO delete_armed(workspace,channel,armed_at) VALUES(?,?,?)", ws.ID, channel, a.builtin.now().Unix())
	}
	if e != nil {
		slog.Warn("delete channel not armed", "workspace", ws.ID, "error", errText(e))
	}
}

// baselineApprovedLocked records the approved threads of channel a scan
// saw before arming it, all or none. A thread carried into epoch is left
// out: its approval is known to be new, and it stays held to its carry
// authorization after the channel arms.
func (a *App) baselineApprovedLocked(wid, channel, epoch string, keys []pluginapi.Key) error {
	// Before the transaction: the database has one connection.
	old := make([]pluginapi.Key, 0, len(keys))
	for _, k := range keys {
		// A thread posted after the rule has no older approval.
		if k.Channel == channel && !a.newThread(wid, k) {
			old = append(old, k)
		}
	}
	keys = old
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer func() { _ = tx.Rollback() }()
	now := a.builtin.now().Unix()
	for _, k := range keys {
		if k.Channel != channel {
			continue
		}
		if _, e = tx.Exec(`INSERT OR IGNORE INTO delete_baseline(workspace,channel,root,at) SELECT ?1,?2,?3,?4
            WHERE NOT EXISTS (SELECT 1 FROM delete_carried WHERE workspace=?1 AND channel=?2 AND root=?3 AND epoch=?5)
            AND NOT EXISTS (SELECT 1 FROM builtin_workflow_runs WHERE workspace=?1 AND channel=?2 AND root=?3
                AND json_extract(state,'$.steps.delete.status')='failed' AND json_extract(state,'$.steps.delete.final')=1)`, wid, k.Channel, k.RootTS, now, epoch); e != nil {
			return e
		}
	}
	return tx.Commit()
}

// hasBaseline reports whether k was archived from an unarmed channel. The
// row is only removed together with the run state that acts on it
// (saveRunTx), so a crash in between never loses the protection.
func (a *App) hasBaseline(ws string, k pluginapi.Key) (bool, error) {
	base, _, e := a.baselineGen(ws, k)
	return base, e
}

// baselineGen is hasBaseline with the row's generation, which every new
// archive of the thread advances (deleteArchived). A worker reads it before
// it reads the archive, and may consume the row only at that generation.
func (a *App) baselineGen(ws string, k pluginapi.Key) (bool, int64, error) {
	var gen int64
	e := a.db.QueryRow("SELECT gen FROM delete_baseline WHERE workspace=? AND channel=? AND root=?", ws, k.Channel, k.RootTS).Scan(&gen)
	if errors.Is(e, sql.ErrNoRows) {
		return false, 0, nil
	}
	return e == nil, gen, e
}

// consumeBaselineTx removes k's baseline row only if it is still at gen: a
// row refreshed by a newer archive (perhaps one showing an old approval)
// stays for the worker that reads that archive.
func consumeBaselineTx(tx interface {
	Exec(string, ...any) (sql.Result, error)
}, ws string, k pluginapi.Key, gen int64) error {
	_, e := tx.Exec("DELETE FROM delete_baseline WHERE workspace=? AND channel=? AND root=? AND gen=?", ws, k.Channel, k.RootTS, gen)
	return e
}

// deleteAllowedNow is the last epoch check, made with capture suspended
// right before a delete: the delete must have been scheduled under (or
// carried into) the current epoch, the thread must not be in the baseline,
// and its channel must be armed or the thread must hold a carry record for
// this epoch. Otherwise a person is asked (errUnproven). A carried thread
// is also held to its carry authorization, which the caller checks on the
// same archive (carryApproved). A thread posted after the epoch began
// passes without either: no reaction on it is older than the rule
// (delete_fresh.go). A delete from another epoch is checked again under
// the current rule (errWorkflowChanged). A called-off delete waits for a
// person: neither deleted nor kept without a word.
func (a *App) deleteAllowedNow(ws pluginapi.Workspace, k pluginapi.Key, epoch string) error {
	return a.deleteGate(ws, k, epoch, false)
}

// deleteGate is deleteAllowedNow; confirmed says a person chose Delete now
// for this thread when ChatKeeper asked (statusConfirm) under this epoch,
// which stands in for the proof that its approval is new and for nothing
// else.
func (a *App) deleteGate(ws pluginapi.Workspace, k pluginapi.Key, epoch string, confirmed bool) error {
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	ep, on, e := a.syncEpochLocked(ws)
	if e != nil {
		return e
	}
	if !on || ep.id != epoch {
		return errWorkflowChanged
	}
	if confirmed || a.newThread(ws.ID, k) {
		return nil
	}
	// A thread seen approved before the rule began never gets here (Gate
	// 8 kept it); one still in the baseline is not proven either way.
	if base, e := a.hasBaseline(ws.ID, k); e != nil || base {
		if e != nil {
			return e
		}
		return errUnproven
	}
	if ep.all {
		return nil
	}
	if armed, e := a.armedLocked(ws.ID, k.Channel); e != nil || armed {
		return e
	}
	if rec, e := a.carryFor(ws.ID, k, ep.id); e != nil || rec != nil {
		return e
	}
	// Scheduled in this epoch with nothing recorded against it, and its
	// channel has still not been read completely.
	return errUnproven
}

// pendingDelete selects the runs whose delete will still happen without a
// new reaction: in the undo window, paused by the brake, or failed and
// waiting for a retry.
const pendingDelete = `(json_extract(state,'$.steps.delete.status') IN ('scheduled','held')
		OR json_extract(state,'$.steps.delete.status')='failed' AND coalesce(json_extract(state,'$.steps.delete.final'),0)=0)`

// queuedDeletes counts the other threads of ws waiting to be deleted that
// count toward the brake: every pending delete (retries included) a person
// has not let through and that does not wait for the legacy minimum age.
func (a *App) queuedDeletes(ws string, k pluginapi.Key) (int, error) {
	var n int
	e := a.db.QueryRow(`SELECT count(*) FROM builtin_workflow_runs WHERE workspace=? AND NOT (channel=? AND root=?)
		AND `+pendingDelete+`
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
	rows, e := a.db.Query("SELECT channel,root FROM builtin_workflow_runs WHERE workspace=? AND "+pendingDelete, wid)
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
		if s == nil || s.Released || s.Error == minAgeWait || s.Status == statusFailed && s.Final {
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
	// runRetry tries a delete that failed for good once more.
	runRetry = "retry"
)

// pendingDeleteAction keeps one thread in the source, or deletes it now instead of
// at the end of its undo window (every gate still applies). Delete now on a
// thread that waits for a person (statusConfirm) is that person's answer,
// under the rule in force now.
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
	case action == runDeleteNow && s.Status == statusConfirm:
		ep, on, e := a.syncEpoch(entry.Workspace)
		if e != nil || !on {
			a.builtin.mu.Unlock()
			return errors.New("this thread's delete can no longer be changed")
		}
		*s = stepState{Status: statusScheduled, Due: now.Unix(), Released: true, Confirmed: true, Epoch: ep.id}
	case action == runRetry && s.Status == statusFailed && s.Final:
		s.Status, s.Due, s.Error, s.Final, s.Attempts = statusScheduled, now.Unix(), "", false, 0
	default:
		a.builtin.mu.Unlock()
		return errors.New("this thread's delete can no longer be changed")
	}
	e = a.saveRun(wid, k, run, now)
	logStep(wid, k, stepDelete, s)
	a.builtin.mu.Unlock()
	if e == nil && (action == runDeleteNow || action == runRetry) {
		a.builtin.enqueue(builtinItem{ws: wid, k: k})
	}
	return e
}

// finalDelete reports a terminal failure, which a rule change leaves alone.
func (a *App) finalDelete(wid string, k pluginapi.Key) (bool, error) {
	var n int
	e := a.db.QueryRow(`SELECT count(*) FROM builtin_workflow_runs WHERE workspace=? AND channel=? AND root=?
 AND json_extract(state,'$.steps.delete.status')='failed' AND json_extract(state,'$.steps.delete.final')=1`, wid, k.Channel, k.RootTS).Scan(&n)
	return n > 0, e
}

// The threads waiting for a person (statusConfirm) form one queue, read
// from the database in full rather than from Activity's recent runs: a
// first install may ask about many threads at once, and none may be lost
// below the most recent ones. Home says how many there are; Activity lists
// them all, a page at a time, with Keep all.
const waitingFilter = "workspace=? AND json_extract(state,'$.steps.delete.status')='" + statusConfirm + "'"

// waitingPageSize is how many waiting threads one Activity page lists.
const waitingPageSize = 25

// waitingCount is how many threads of ws wait for a person.
func (a *App) waitingCount(wid string) int {
	var n int
	if e := a.db.QueryRow("SELECT count(*) FROM builtin_workflow_runs WHERE "+waitingFilter, wid).Scan(&n); e != nil {
		return 0
	}
	return n
}

// waitingKeys lists the waiting threads of ws, newest first, limit from
// offset; a negative limit lists them all.
func (a *App) waitingKeys(wid string, offset, limit int) ([]pluginapi.Key, error) {
	rows, e := a.db.Query("SELECT channel,root FROM builtin_workflow_runs WHERE "+waitingFilter+" ORDER BY updated DESC, channel, root LIMIT ? OFFSET ?", wid, limit, offset)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	keys := []pluginapi.Key{}
	for rows.Next() {
		var k pluginapi.Key
		if e := rows.Scan(&k.Channel, &k.RootTS); e != nil {
			return nil, e
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// Decisions on every waiting thread at once.
const (
	waitingKeep   = "keep_all"
	waitingDelete = "delete_all"
)

// decideWaiting answers every thread of ws that waits for a person.
// waitingKeep keeps them all. waitingDelete is the person's answer for
// each, under the rule in force now, but never more than the brake allows
// at once: with the other queued deletes it counts past deleteBrakeLimit,
// or the brake is already on, and every one is paused (statusHeld) until
// the person chooses Delete them or Keep them all. It returns how many
// threads it changed.
func (a *App) decideWaiting(ctx context.Context, wid, decision string) (int, error) {
	if decision != waitingKeep && decision != waitingDelete {
		return 0, errors.New("unknown decision")
	}
	a.builtin.mu.Lock()
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		a.builtin.mu.Unlock()
		return 0, errors.New("unknown workspace")
	}
	keys, e := a.waitingKeys(wid, 0, -1)
	if e != nil || len(keys) == 0 {
		a.builtin.mu.Unlock()
		return 0, e
	}
	now := a.builtin.now()
	var ep epochState
	hold := false
	if decision == waitingDelete {
		var on bool
		if ep, on, e = a.syncEpoch(entry.Workspace); e != nil || !on {
			a.builtin.mu.Unlock()
			return 0, errors.New("these threads' deletes can no longer be changed")
		}
		queued, e := a.queuedDeletes(wid, pluginapi.Key{})
		if e != nil {
			a.builtin.mu.Unlock()
			return 0, e
		}
		if tripped, _ := a.brake(wid); tripped || queued+len(keys) > deleteBrakeLimit {
			hold = true
			a.tripBrake(wid, queued+len(keys))
		}
	}
	changed := []pluginapi.Key{}
	for _, k := range keys {
		run, e := a.loadRun(wid, k)
		if e != nil || run == nil {
			continue
		}
		s := run.Steps[stepDelete]
		if s == nil || s.Status != statusConfirm {
			continue
		}
		switch {
		case decision == waitingKeep:
			a.setMarker(ctx, entry, k, s, false)
			*s = stepState{Status: statusSkipped, Error: keptAll, At: now.Unix()}
		case hold:
			*s = stepState{Status: statusHeld, Error: heldReason, Confirmed: true, Epoch: ep.id, At: now.Unix()}
		default:
			// Not released: the brake still counts and stops them.
			*s = stepState{Status: statusScheduled, Due: now.Unix(), Confirmed: true, Epoch: ep.id}
		}
		if e := a.saveRun(wid, k, run, now); e != nil {
			a.builtin.mu.Unlock()
			return len(changed), e
		}
		logStep(wid, k, stepDelete, s)
		changed = append(changed, k)
	}
	a.builtin.mu.Unlock()
	slog.Info("waiting threads decided", "workspace", wid, "decision", decision, "threads", len(changed), "paused", hold)
	if decision == waitingDelete && !hold {
		for _, k := range changed {
			a.builtin.enqueue(builtinItem{ws: wid, k: k})
		}
	}
	return len(changed), nil
}
