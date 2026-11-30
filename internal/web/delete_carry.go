package web

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Carrying a pending delete across a rule change
// (docs/design/v2-non-technical.md, "#95 in detail").
//
// When a new delete epoch starts, each delete pending under the epoch right
// before it is checked once, inside the transaction that writes the new
// epoch (startEpochLocked). It is carried only on evidence both rules
// accept: its channel is in both, its approval was already known to be new
// (armed channel, or a carry record for the old epoch, and no baseline row),
// and a reaction on the stored thread approves under the old rule and the
// new one. Those reactions are its authorizers, kept in delete_carried with
// the rule and epoch the delete was scheduled under. Every later change
// only removes authorizers, never adds one, and the origin never changes;
// the delete itself keeps its state, deadline and marker, only its epoch is
// rewritten. Right before deleting, a carried thread must still be approved
// by a listed authorizer under both the origin rule and the current one
// (carryApproved): a reaction that only the newer rule allows never counts.

// authorizer identifies one reaction: reactions carry no time when read
// back, so it is who, which emoji and on which message.
type authorizer struct {
	Emoji     string `json:"emoji"`
	Actor     string `json:"actor"`
	MessageTS string `json:"message_ts"`
}

// carryRecord is a delete_carried row.
type carryRecord struct {
	epoch, originEpoch, originRule string
	authorizers                    []authorizer
	hops                           int
	// damaged: the stored authorizers could not be read.
	damaged bool
}

// querier is *sql.DB or *sql.Tx.
type querier interface {
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}

// carryRecordOf reads k's carry record, nil when it has none.
func carryRecordOf(q querier, wid string, k pluginapi.Key) (*carryRecord, error) {
	r, raw := &carryRecord{}, ""
	e := q.QueryRow("SELECT epoch, origin_epoch, origin_rule, authorizers, hops FROM delete_carried WHERE workspace=? AND channel=? AND root=?", wid, k.Channel, k.RootTS).
		Scan(&r.epoch, &r.originEpoch, &r.originRule, &raw, &r.hops)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	r.damaged = json.Unmarshal([]byte(raw), &r.authorizers) != nil
	return r, nil
}

// carryFor is k's carry record for epoch, nil when it has none: a record
// for another epoch is not evidence.
func (a *App) carryFor(wid string, k pluginapi.Key, epoch string) (*carryRecord, error) {
	if epoch == "" {
		return nil, nil
	}
	r, e := carryRecordOf(a.db, wid, k)
	if e != nil || r == nil || r.epoch != epoch {
		return nil, e
	}
	return r, nil
}

func intersect(a, b []string) []string {
	out := []string{}
	for _, v := range a {
		if slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}

// bothRules is the rule that approves only what a and b both approve: an
// approval emoji of both, from someone who may delete under both, on the
// first message unless replies count in both.
func bothRules(a, b deleteRule) deleteRule {
	out := b
	out.Approval.Reactions = intersect(a.Approval.Reactions, b.Approval.Reactions)
	out.Approval.Owners = intersect(a.Approval.Owners, b.Approval.Owners)
	if a.Approval.Who != b.Approval.Who {
		out.Approval.Who = ""
	}
	out.InThread = a.InThread && b.InThread
	return out
}

// underRule is ws with rule's delete approval, for approved().
func underRule(ws pluginapi.Workspace, rule deleteRule) pluginapi.Workspace {
	t := rule.Approval
	ws.Cleanup.Approval = &t
	ws.Workflow.Delete.InThread = rule.InThread
	return ws
}

// messageReactions lists every reaction on msgs.
func messageReactions(msgs []pluginapi.Message) []authorizer {
	out := []authorizer{}
	for _, m := range msgs {
		ts, _ := m["ts"].(string)
		raw, _ := json.Marshal(m["reactions"])
		var rs []struct {
			Name  string   `json:"name"`
			Users []string `json:"users"`
		}
		if json.Unmarshal(raw, &rs) != nil {
			continue
		}
		for _, r := range rs {
			for _, u := range r.Users {
				out = append(out, authorizer{Emoji: r.Name, Actor: u, MessageTS: ts})
			}
		}
	}
	return out
}

// onlyReactions is msgs with every reaction removed except those in keep.
func onlyReactions(msgs []pluginapi.Message, keep []authorizer) []pluginapi.Message {
	out := make([]pluginapi.Message, len(msgs))
	for i, m := range msgs {
		c := pluginapi.Message{}
		for k, v := range m {
			if k != "reactions" {
				c[k] = v
			}
		}
		ts, _ := m["ts"].(string)
		users := map[string][]string{}
		names := []string{}
		for _, r := range keep {
			if r.MessageTS != ts {
				continue
			}
			if _, seen := users[r.Emoji]; !seen {
				names = append(names, r.Emoji)
			}
			if !slices.Contains(users[r.Emoji], r.Actor) {
				users[r.Emoji] = append(users[r.Emoji], r.Actor)
			}
		}
		if len(names) > 0 {
			rs := []any{}
			for _, n := range names {
				rs = append(rs, map[string]any{"name": n, "users": users[n], "count": len(users[n])})
			}
			c["reactions"] = rs
		}
		out[i] = c
	}
	return out
}

// authorizersUnder lists the reactions on msgs that each approve the thread
// under rule; with restrict, only reactions also in among are looked at.
// Each is judged alone by approved(), the check every delete uses.
func authorizersUnder(ws pluginapi.Workspace, rule deleteRule, msgs []pluginapi.Message, among []authorizer, restrict bool) []authorizer {
	out := []authorizer{}
	w := underRule(ws, rule)
	for _, r := range messageReactions(msgs) {
		if restrict && !slices.Contains(among, r) {
			continue
		}
		if !slices.Contains(out, r) && approved(w, onlyReactions(msgs, []authorizer{r})) {
			out = append(out, r)
		}
	}
	return out
}

// carryApproved is the carry authorization: with the reactions on msgs
// reduced to rec's authorizers, the thread is still approved under both the
// rule its delete was scheduled under and ws's current rule. A damaged
// record approves nothing.
func carryApproved(ws pluginapi.Workspace, rec *carryRecord, msgs []pluginapi.Message) bool {
	var origin deleteRule
	if rec.damaged || len(rec.authorizers) == 0 || rec.originRule == "" || json.Unmarshal([]byte(rec.originRule), &origin) != nil {
		return false
	}
	present := []authorizer{}
	for _, r := range messageReactions(msgs) {
		if slices.Contains(rec.authorizers, r) {
			present = append(present, r)
		}
	}
	return approved(underRule(ws, bothRules(origin, deleteRuleOf(ws))), onlyReactions(msgs, present))
}

// carryLost keeps a carried thread whose carry authorization is gone: it
// removes the record and, when another reaction on msgs approves under the
// current rule alone, writes the thread's baseline row in the same
// transaction, so that reaction (it was there before the rule allowed it)
// never deletes the thread. It returns the reason the thread is kept.
func (a *App) carryLost(ws pluginapi.Workspace, k pluginapi.Key, rec *carryRecord, msgs []pluginapi.Message) (string, error) {
	reason, other := keptCarryGone, approved(ws, msgs)
	var origin deleteRule
	switch {
	case rec.damaged || len(rec.authorizers) == 0 || rec.originRule == "" || json.Unmarshal([]byte(rec.originRule), &origin) != nil:
		reason = keptRule
	case other:
		reason = keptCarryOther
	}
	tx, e := a.db.Begin()
	if e != nil {
		return "", e
	}
	defer func() { _ = tx.Rollback() }()
	if _, e = tx.Exec("DELETE FROM delete_carried WHERE workspace=? AND channel=? AND root=?", ws.ID, k.Channel, k.RootTS); e != nil {
		return "", e
	}
	if other {
		if _, e = tx.Exec("INSERT OR IGNORE INTO delete_baseline(workspace,channel,root,at) VALUES(?,?,?,?)", ws.ID, k.Channel, k.RootTS, a.builtin.now().Unix()); e != nil {
			return "", e
		}
	}
	return reason, tx.Commit()
}

// carryTx decides, inside the transaction that starts epoch ep, what
// happens to every delete of ws pending under the epoch before it (old,
// with its stored rule): carried on its authorizers, or kept with the
// reason. Nothing is armed here.
func (a *App) carryTx(tx *sql.Tx, ws pluginapi.Workspace, old epochState, oldRule string, ep epochState, now int64) error {
	rows, e := tx.Query("SELECT channel, root, state FROM builtin_workflow_runs WHERE workspace=? AND "+pendingDelete, ws.ID)
	if e != nil {
		return e
	}
	type pending struct {
		k   pluginapi.Key
		raw string
	}
	list := []pending{}
	for rows.Next() {
		var p pending
		if e = rows.Scan(&p.k.Channel, &p.k.RootTS, &p.raw); e != nil {
			_ = rows.Close()
			return e
		}
		list = append(list, p)
	}
	if e = rows.Close(); e != nil {
		return e
	}
	var from *deleteRule
	if r := (deleteRule{}); old.id != "" && oldRule != "" && json.Unmarshal([]byte(oldRule), &r) == nil {
		from = &r
	}
	for _, p := range list {
		run := &runState{}
		if json.Unmarshal([]byte(p.raw), run) != nil || run.Steps[stepDelete] == nil {
			continue
		}
		s := run.Steps[stepDelete]
		rec, e := carryRecordOf(tx, ws.ID, p.k)
		if e != nil {
			return e
		}
		if rec != nil && rec.epoch != old.id {
			rec = nil
		}
		reason, auth, e := a.carryDecision(tx, ws, old, from, ep, p.k, s, rec)
		if e != nil {
			return e
		}
		if reason != "" {
			// Kept. The marker comes off at the next reconcile, which may
			// call the source; nothing here does.
			*s = stepState{Status: statusSkipped, Error: reason, At: now, Marked: s.Marked}
			b, e := json.Marshal(run)
			if e != nil {
				return e
			}
			if _, e = tx.Exec("UPDATE builtin_workflow_runs SET state=?, due=?, updated=? WHERE workspace=? AND channel=? AND root=?", string(b), run.due(), now, ws.ID, p.k.Channel, p.k.RootTS); e != nil {
				return e
			}
			if _, e = tx.Exec("DELETE FROM delete_carried WHERE workspace=? AND channel=? AND root=?", ws.ID, p.k.Channel, p.k.RootTS); e != nil {
				return e
			}
			slog.Info("delete rule changed; thread kept", "workspace", ws.ID, "channel", p.k.Channel, "root", p.k.RootTS, "reason", reason)
			continue
		}
		authJSON, e := json.Marshal(auth)
		if e != nil {
			return e
		}
		if rec == nil {
			_, e = tx.Exec("INSERT OR REPLACE INTO delete_carried(workspace,channel,root,epoch,origin_epoch,origin_rule,authorizers,hops) VALUES(?,?,?,?,?,?,?,1)",
				ws.ID, p.k.Channel, p.k.RootTS, ep.id, old.id, oldRule, string(authJSON))
		} else {
			_, e = tx.Exec("UPDATE delete_carried SET epoch=?, authorizers=?, hops=hops+1 WHERE workspace=? AND channel=? AND root=?", ep.id, string(authJSON), ws.ID, p.k.Channel, p.k.RootTS)
		}
		if e != nil {
			return e
		}
		// Only the epoch changes: status, deadline, attempts, marker and a
		// person's release stay exactly as they were.
		if _, e = tx.Exec("UPDATE builtin_workflow_runs SET state=json_set(state,'$.steps.delete.epoch',?) WHERE workspace=? AND channel=? AND root=?", ep.id, ws.ID, p.k.Channel, p.k.RootTS); e != nil {
			return e
		}
		slog.Info("delete rule changed; the new rule still deletes this thread", "workspace", ws.ID, "channel", p.k.Channel, "root", p.k.RootTS)
	}
	return nil
}

// carryDecision returns why the delete s of k, pending when epoch ep starts,
// is kept, or "" and its authorizers when it is carried. from is the rule
// of the epoch before (nil: unknown); rec is k's carry record for that epoch.
func (a *App) carryDecision(tx *sql.Tx, ws pluginapi.Workspace, old epochState, from *deleteRule, ep epochState, k pluginapi.Key, s *stepState, rec *carryRecord) (string, []authorizer, error) {
	// Only a delete of the epoch right before, whose rule is known.
	if from == nil || s.Epoch != old.id {
		return keptRule, nil, nil
	}
	to := deleteRuleOf(ws)
	watched := func(r deleteRule) bool { return r.Auto || slices.Contains(r.Channels, k.Channel) }
	if !watched(*from) || !watched(to) {
		return keptChannel, nil, nil
	}
	// Its approval must already be known to be new under the old epoch.
	var n int
	if e := tx.QueryRow("SELECT count(*) FROM delete_baseline WHERE workspace=? AND channel=? AND root=?", ws.ID, k.Channel, k.RootTS).Scan(&n); e != nil {
		return "", nil, e
	}
	if n > 0 {
		return keptBefore, nil, nil
	}
	if rec == nil && !old.all {
		if e := tx.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace=? AND channel=?", ws.ID, k.Channel).Scan(&n); e != nil {
			return "", nil, e
		}
		if n == 0 {
			return keptRule, nil, nil
		}
	}
	var origin deleteRule
	if rec != nil && (rec.damaged || len(rec.authorizers) == 0 || rec.originRule == "" || json.Unmarshal([]byte(rec.originRule), &origin) != nil) {
		return keptRule, nil, nil
	}
	snap, e := readSnapshot(a.ctx, ws, k)
	if e != nil || snap == nil || len(snap.Messages) == 0 {
		return keptRule, nil, nil
	}
	plugin, ok := pluginapi.Lookup(ws.Platform)
	if !ok {
		return keptRule, nil, nil
	}
	if !covers(to.Trigger.Reactions, from.Trigger.Reactions) {
		return keptArchiveEmoji, nil, nil
	}
	if !threadMatches(config.Entry{Workspace: ws, Plugin: plugin}, snap.Messages) {
		return keptArchiveRule, nil, nil
	}
	// A reaction counts only if it approves under both rules; with another
	// capture view, only one on the first message, which every view sees.
	both := bothRules(*from, to)
	if old.view != ep.view {
		both.InThread = false
	}
	var among []authorizer
	if rec != nil {
		among = rec.authorizers
	}
	if auth := authorizersUnder(ws, both, snap.Messages, among, rec != nil); len(auth) > 0 {
		return "", auth, nil
	}
	// Why not: the emoji, where the reaction is, or who made it.
	anywhere := both
	anywhere.InThread = true
	emoji := anywhere
	emoji.Approval.Owners = from.Approval.Owners
	emoji.Approval.Who = from.Approval.Who
	switch {
	case len(authorizersUnder(ws, emoji, snap.Messages, among, rec != nil)) == 0:
		return keptDeleteEmoji, nil, nil
	case len(authorizersUnder(ws, anywhere, snap.Messages, among, rec != nil)) > 0:
		return keptReply, nil, nil
	}
	if approved(ws, snap.Messages) {
		return keptApprovalEarly, nil, nil
	}
	return keptApprovalGone, nil, nil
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

// mergeDelete is the delete step to store when the stored one (cur) is no
// longer the one this run state was loaded with (loaded): a new epoch
// started meanwhile and either carried the delete (its epoch was rewritten)
// or kept it. A stale copy never undoes that: a keep stands, and a carried
// delete keeps its new epoch. Only a delete that already happened wins.
func mergeDelete(mine, loaded, cur *stepState) *stepState {
	switch {
	case cur == nil || mine == nil || loaded == nil || *cur == *loaded:
		return mine
	case mine.Status == statusDone:
		return mine
	case cur.Status == statusSkipped && loaded.Status != statusSkipped:
		kept := *cur
		kept.Marked = mine.Marked
		return &kept
	case loaded.Status == statusSkipped && cur.Status == statusWaiting && mine.Status == statusSkipped && mine.Error == loaded.Error && (loaded.Error == keptCarryGone || loaded.Error == keptCarryOther):
		// Capture observed all approvals absent after this stale worker loaded
		// the kept carry. Preserve the wait for a fresh reaction.
		renewed := *cur
		return &renewed
	case cur.Epoch != loaded.Epoch && mine.Epoch == loaded.Epoch:
		carried := *mine
		carried.Epoch = cur.Epoch
		return &carried
	}
	return mine
}

// renewCarryReaction runs only for the thread just re-archived, under
// epochMu. Observing every eligible approval absent permits a later fresh
// reaction; an old approval that remains can never renew a kept carry.
func (a *App) renewCarryReaction(ws pluginapi.Workspace, k pluginapi.Key) error {
	if !stepEnabled(ws, stepDelete) {
		return nil
	}
	run, e := a.loadRun(ws.ID, k)
	if e != nil {
		return e
	}
	if run == nil {
		return nil
	}
	s := run.Steps[stepDelete]
	if s == nil || s.Status != statusSkipped || (s.Error != keptCarryGone && s.Error != keptCarryOther) {
		return nil
	}
	snap, e := readSnapshot(a.ctx, ws, k)
	if e != nil || snap == nil || len(snap.Messages) == 0 || approved(ws, snap.Messages) {
		return e
	}
	// Capture must not save the whole run: the worker may have completed
	// another step since loadRun. Change only this field in the latest row.
	_, e = a.db.Exec(`UPDATE builtin_workflow_runs SET state=json_set(state,'$.steps.delete.status',?)
        WHERE workspace=? AND channel=? AND root=?
        AND json_extract(state,'$.steps.delete.status')='skipped'
        AND json_extract(state,'$.steps.delete.error') IN (?,?)`,
		statusWaiting, ws.ID, k.Channel, k.RootTS, keptCarryGone, keptCarryOther)
	return e
}
