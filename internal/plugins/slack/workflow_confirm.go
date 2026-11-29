package slack

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Trusted identity for workflow steps.
//
// Slack's function_executed event names no one: its documented fields are
// function, inputs, function_execution_id, workflow_execution_id, event_ts
// and bot_access_token (https://docs.slack.dev/reference/events/function_executed).
// A user_id input is whatever the workflow's author mapped into it, and
// interactivity inputs are not available to custom steps in Workflow Builder.
// The only Slack-attested person is the user of a block_actions interaction
// ("The user who interacted to trigger this request",
// https://docs.slack.dev/reference/interaction-payloads/block_actions-payload),
// delivered over the app's authenticated Socket Mode connection.
//
// So when the host needs a real person (delete, a private conversation, an
// owner-only archive) it returns a ConfirmError; the step stays open while
// ChatKeeper sends the named person a direct message with Confirm and Cancel
// buttons, and only that person's click dispatches the request again with
// VerifiedActor set. Anything else (no person, message not delivered, a click
// by someone else, no click in time) fails the step.

const (
	confirmAction = "chatkeeper_step_confirm"
	cancelAction  = "chatkeeper_step_cancel"
	// confirmWait stays under the 15 minutes a step's token is valid.
	confirmWait = 10 * time.Minute
	maxPending  = 64
	// approvalTTL is how long one confirmation covers the same workflow,
	// person and conversation for steps other than delete.
	approvalTTL  = 24 * time.Hour
	maxApprovals = 1024
	// pendingFile holds waiting confirmations in the workspace's state
	// folder, so a restart neither loses nor silently drops them.
	pendingFile = "workflow-pending.json"
)

// now is the clock for confirmations; tests move it.
var now = time.Now

// pendingRecord is what survives a restart. It holds no token: a recovered
// step is completed with the bot token, which functions.complete* accepts
// (workflow tokens are a subset of bot tokens and expire after 15 minutes).
type pendingRecord struct {
	Nonce       string    `json:"nonce"`
	Execution   string    `json:"function_execution_id"`
	Workflow    string    `json:"workflow"`
	Team        string    `json:"team"`
	Actor       string    `json:"user"`
	Action      string    `json:"kind"`
	Channel     string    `json:"channel,omitempty"`
	RootTS      string    `json:"root_ts,omitempty"`
	Query       string    `json:"query,omitempty"`
	Format      string    `json:"format,omitempty"`
	Folder      string    `json:"folder,omitempty"`
	Limit       int       `json:"limit,omitempty"`
	OutputLimit int       `json:"output_limit,omitempty"`
	Deadline    time.Time `json:"deadline"`
	DMChannel   string    `json:"dm_channel,omitempty"`
	DMTS        string    `json:"dm_ts,omitempty"`
}

func (r pendingRecord) request(access pluginapi.ActionAccess) pluginapi.ActionRequest {
	return pluginapi.ActionRequest{Action: r.Action, Thread: pluginapi.Key{Channel: r.Channel, RootTS: r.RootTS}, Actor: r.Actor, Access: access, Query: r.Query, Format: r.Format, Folder: r.Folder, Limit: r.Limit, OutputLimit: r.OutputLimit}
}

type pendingStep struct {
	rec      pendingRecord
	access   pluginapi.ActionAccess
	complete pluginapi.ActionComplete
	dispatch pluginapi.ActionDispatcher
	client   *Client
	timer    *time.Timer
	file     string
}

// pending outlives sessions: a click may arrive on a reconnected session.
var pending = struct {
	sync.Mutex
	m         map[string]*pendingStep
	recovered map[string]bool
}{m: map[string]*pendingStep{}, recovered: map[string]bool{}}

func takePending(nonce string, match func(*pendingStep) bool) *pendingStep {
	pending.Lock()
	defer pending.Unlock()
	p := pending.m[nonce]
	if p == nil || match != nil && !match(p) {
		return nil
	}
	delete(pending.m, nonce)
	if p.timer != nil {
		p.timer.Stop()
	}
	savePendingLocked(p.file, p.client)
	return p
}

// savePendingLocked rewrites file with every confirmation it owns. The
// caller holds pending.
func savePendingLocked(file string, c *Client) {
	if file == "" {
		return
	}
	recs := []pendingRecord{}
	for _, p := range pending.m {
		if p.file == file {
			recs = append(recs, p.rec)
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Nonce < recs[j].Nonce })
	b, _ := json.MarshalIndent(struct {
		Version int             `json:"version"`
		Pending []pendingRecord `json:"pending"`
	}{1, recs}, "", " ")
	if e := writePrivate(file, b); e != nil && c != nil && c.log != nil {
		c.log.Warn("workflow confirmations not saved", "error", e.Error())
	}
}

// writePrivate replaces file atomically with a new 0600 file created
// exclusively in the same 0700 folder; a symlink at file is replaced, never
// followed.
func writePrivate(file string, data []byte) error {
	dir := filepath.Dir(file)
	if e := os.MkdirAll(dir, 0o700); e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, "."+filepath.Base(file)+".*.tmp")
	if e != nil {
		return e
	}
	tmp := f.Name()
	if e = f.Chmod(0o600); e == nil {
		_, e = f.Write(data)
	}
	if e == nil {
		e = f.Sync()
	}
	if c := f.Close(); e == nil {
		e = c
	}
	if e == nil {
		e = os.Rename(tmp, file)
	}
	if e != nil {
		_ = os.Remove(tmp)
	}
	return e
}

func (s *Session) pendingPath() string {
	if s.stateDir == "" {
		return ""
	}
	return filepath.Join(s.stateDir, pendingFile)
}

// armLocked starts the expiry timer; the caller holds pending.
func armLocked(p *pendingStep, d time.Duration) {
	nonce := p.rec.Nonce
	p.timer = time.AfterFunc(max(d, 0), func() {
		expirePending(nonce, "the person did not confirm within 10 minutes; nothing was done")
	})
}

func expirePending(nonce, reason string) {
	q := takePending(nonce, nil)
	if q == nil {
		return
	}
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	q.update(c, "This request expired without confirmation. Run the workflow again if you still want it.")
	q.complete(c, pluginapi.ActionResult{}, errors.New(reason))
}

// recoverPending reloads confirmations saved by an earlier run, once per
// process and workspace: live ones get their timer back (their buttons keep
// working), expired or undeliverable ones are failed and their message
// marked expired.
func (s *Session) recoverPending(ctx context.Context) {
	file := s.pendingPath()
	if file == "" {
		return
	}
	pending.Lock()
	if pending.recovered[file] {
		pending.Unlock()
		return
	}
	pending.recovered[file] = true
	pending.Unlock()
	b, e := os.ReadFile(file)
	if e != nil {
		return
	}
	var doc struct {
		Pending []pendingRecord `json:"pending"`
	}
	if json.Unmarshal(b, &doc) != nil {
		if s.client.log != nil {
			s.client.log.Warn("workflow confirmations unreadable; ignored")
		}
		return
	}
	s.initSteps()
	expired := []string{}
	pending.Lock()
	for _, r := range doc.Pending {
		if !executionPattern.MatchString(r.Execution) || len(r.Nonce) != 32 || pending.m[r.Nonce] != nil || r.Team != s.team || !id(r.Actor, "user") {
			continue
		}
		p := &pendingStep{rec: r, access: s.access, complete: s.stepCompleter(r.Execution, s.client.token), dispatch: s.actions, client: s.client, file: file}
		pending.m[r.Nonce] = p
		if left := r.Deadline.Sub(now()); left <= 0 || r.DMChannel == "" || s.actions == nil {
			expired = append(expired, r.Nonce)
		} else {
			armLocked(p, left)
		}
	}
	savePendingLocked(file, s.client)
	pending.Unlock()
	for _, nonce := range expired {
		expirePending(nonce, "the confirmation expired while ChatKeeper was restarting; nothing was done")
	}
}

// approvals remembers confirmations for steps other than delete, keyed by
// team, workflow, person and conversation ("" for search).
var approvals = struct {
	sync.Mutex
	m map[string]time.Time
}{m: map[string]time.Time{}}

func approvalKey(team, workflow, user, channel string) string {
	return team + "|" + workflow + "|" + user + "|" + channel
}

func approved(team, workflow, user, channel string) bool {
	if workflow == "" {
		return false
	}
	approvals.Lock()
	defer approvals.Unlock()
	at, ok := approvals.m[approvalKey(team, workflow, user, channel)]
	return ok && now().Sub(at) < approvalTTL
}

func approve(team, workflow, user, channel string) {
	if workflow == "" {
		return
	}
	approvals.Lock()
	defer approvals.Unlock()
	if len(approvals.m) >= maxApprovals {
		for k, at := range approvals.m {
			if now().Sub(at) >= approvalTTL {
				delete(approvals.m, k)
			}
		}
		if len(approvals.m) >= maxApprovals {
			approvals.m = map[string]time.Time{}
		}
	}
	approvals.m[approvalKey(team, workflow, user, channel)] = now()
}

// stepMeta identifies one step run for confirmations.
type stepMeta struct {
	execution string
	// workflow scopes cached approvals. Slack's function_executed event
	// carries workflow_execution_id but no workflow id, so an approval
	// covers the rest of that run, never another workflow.
	workflow string
}

// confirming wraps a step's completion: a ConfirmError from the host turns
// into a confirmation request instead of a failure, or, for steps other than
// delete, reuses a recent approval by the same person for the same workflow
// and conversation.
func (s *Session) confirming(req pluginapi.ActionRequest, meta stepMeta, complete pluginapi.ActionComplete) pluginapi.ActionComplete {
	return func(ctx context.Context, result pluginapi.ActionResult, err error) {
		c, ok := pluginapi.NeedsConfirmation(err)
		if !ok {
			complete(ctx, result, err)
			return
		}
		if req.VerifiedActor != "" {
			complete(ctx, pluginapi.ActionResult{}, errors.New("the confirmation did not authorize this step"))
			return
		}
		if req.Action != pluginapi.ActionDeleteThread && id(req.Actor, "user") && s.actions != nil && approved(s.team, meta.workflow, req.Actor, req.Thread.Channel) {
			next := req
			next.VerifiedActor = req.Actor
			s.actions.Dispatch(next, s.confirming(next, meta, complete))
			return
		}
		if e := s.askConfirmation(ctx, req, meta, complete, c.Prompt); e != nil {
			complete(ctx, pluginapi.ActionResult{}, e)
		}
	}
}

func threadURL(k pluginapi.Key) string {
	return "https://slack.com/archives/" + url.PathEscape(k.Channel) + "/p" + strings.ReplaceAll(k.RootTS, ".", "")
}

func (s *Session) askConfirmation(ctx context.Context, req pluginapi.ActionRequest, meta stepMeta, complete pluginapi.ActionComplete, prompt string) error {
	if !id(req.Actor, "user") {
		return errors.New("this step needs a person to confirm it: set the step's Person to the person who reacted")
	}
	var raw [16]byte
	if _, e := rand.Read(raw[:]); e != nil {
		return errors.New("could not start the confirmation")
	}
	nonce := hex.EncodeToString(raw[:])
	rec := pendingRecord{Nonce: nonce, Execution: meta.execution, Workflow: meta.workflow, Team: s.team, Actor: req.Actor, Action: req.Action, Channel: req.Thread.Channel, RootTS: req.Thread.RootTS, Query: req.Query, Format: req.Format, Folder: req.Folder, Limit: req.Limit, OutputLimit: req.OutputLimit, Deadline: now().Add(confirmWait)}
	p := &pendingStep{rec: rec, access: req.Access, complete: complete, dispatch: s.actions, client: s.client, file: s.pendingPath()}
	pending.Lock()
	if len(pending.m) >= maxPending {
		pending.Unlock()
		return errors.New("too many steps are waiting for confirmation; try again later")
	}
	pending.m[nonce] = p
	armLocked(p, confirmWait)
	savePendingLocked(p.file, p.client)
	pending.Unlock()

	what := "*A workflow asks ChatKeeper to " + prompt + "* (<" + threadURL(req.Thread) + "|this thread>)."
	if req.Thread.Channel == "" {
		what = "*A workflow asks ChatKeeper to " + prompt + ".*"
	}
	text := what + "\nYou were named as the person running it. Only confirm if you started this workflow."
	label, style := "Confirm", "primary"
	if req.Action == pluginapi.ActionDeleteThread {
		label, style = "Delete thread", "danger"
	} else {
		text += " Confirming also approves this workflow run's other ChatKeeper steps here for 24 hours; deleting always asks again."
	}
	blocks := []any{
		map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}},
		map[string]any{"type": "actions", "block_id": "chatkeeper_confirm", "elements": []any{
			map[string]any{"type": "button", "action_id": confirmAction, "value": nonce, "style": style, "text": map[string]any{"type": "plain_text", "text": label}},
			map[string]any{"type": "button", "action_id": cancelAction, "value": nonce, "text": map[string]any{"type": "plain_text", "text": "Cancel"}},
		}},
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	doc, e := postJSON(c, s.client, "chat.postMessage", map[string]any{"channel": req.Actor, "text": "ChatKeeper: confirm a workflow step", "blocks": blocks, "unfurl_links": false})
	if e != nil {
		takePending(nonce, nil)
		return errors.New("could not send the confirmation message to the step's person; check that the app has chat:write and Interactivity is on (see Settings > Workflow steps)")
	}
	pending.Lock()
	if pending.m[nonce] == p {
		p.rec.DMChannel, p.rec.DMTS = str(doc["channel"]), str(doc["ts"])
		savePendingLocked(p.file, p.client)
	}
	pending.Unlock()
	return nil
}

// update replaces the confirmation message so its buttons cannot be reused.
func (p *pendingStep) update(ctx context.Context, text string) {
	pending.Lock()
	channel, ts := p.rec.DMChannel, p.rec.DMTS
	pending.Unlock()
	if channel == "" || ts == "" {
		return
	}
	_, _ = postJSON(ctx, p.client, "chat.update", map[string]any{"channel": channel, "ts": ts, "text": text, "blocks": []any{map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}}}})
}

type blockActions struct {
	Type string `json:"type"`
	Team struct {
		ID string `json:"id"`
	} `json:"team"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
	Container struct {
		ChannelID string `json:"channel_id"`
		MessageTS string `json:"message_ts"`
	} `json:"container"`
	Actions []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
}

// interaction handles a confirmation click. The clicker comes from Slack, not
// from the workflow; only the person the message was sent to, clicking in
// that message, counts.
func (s *Session) interaction(ctx context.Context, raw json.RawMessage) {
	var ev blockActions
	if json.Unmarshal(raw, &ev) != nil || ev.Type != "block_actions" || ev.Team.ID != s.team || len(ev.Actions) != 1 || !id(ev.User.ID, "user") {
		return
	}
	act := ev.Actions[0]
	if act.ActionID != confirmAction && act.ActionID != cancelAction {
		return
	}
	p := takePending(act.Value, func(p *pendingStep) bool {
		return p.rec.Team == ev.Team.ID && p.rec.Actor == ev.User.ID && p.rec.DMChannel != "" && p.rec.DMChannel == ev.Container.ChannelID && p.rec.DMTS == ev.Container.MessageTS
	})
	if p == nil {
		return
	}
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if act.ActionID == cancelAction {
		p.update(c, "Cancelled by <@"+ev.User.ID+">. Nothing was done.")
		p.complete(c, pluginapi.ActionResult{}, errors.New("the person running the workflow cancelled this step"))
		return
	}
	p.update(c, "Confirmed by <@"+ev.User.ID+">. The workflow's activity shows the result.")
	req := p.rec.request(p.access)
	req.VerifiedActor = ev.User.ID
	if p.dispatch == nil {
		p.complete(c, pluginapi.ActionResult{}, errors.New("workflow steps are turned off"))
		return
	}
	if req.Action != pluginapi.ActionDeleteThread {
		approve(p.rec.Team, p.rec.Workflow, ev.User.ID, req.Thread.Channel)
	}
	p.dispatch.Dispatch(req, s.confirming(req, stepMeta{p.rec.Execution, p.rec.Workflow}, p.complete))
}

// postJSON calls a write method with the bot token.
func postJSON(ctx context.Context, c *Client, method string, body map[string]any) (map[string]any, error) {
	var doc map[string]any
	e := postStepDoc(ctx, c.http, method, c.token, body, &doc)
	return doc, e
}

// stepAccess answers channel visibility for the host, cached briefly.
type stepAccess struct {
	client *Client
	mu     sync.Mutex
	member map[string]cached[map[string]bool]
}

type cached[T any] struct {
	v  T
	at time.Time
}

const (
	accessTTL      = 2 * time.Minute
	maxAccessCache = 512
	maxMemberPages = 20
)

func newStepAccess(c *Client) *stepAccess {
	return &stepAccess{client: c, member: map[string]cached[map[string]bool]{}}
}

// Member reads the channel's member list (the bot is a member of every
// captured channel). A list too long to read denies.
func (a *stepAccess) Member(ctx context.Context, user, channel string) (bool, error) {
	if !id(user, "user") || !id(channel, "channel") {
		return false, nil
	}
	a.mu.Lock()
	if v, ok := a.member[channel]; ok && time.Since(v.at) < accessTTL {
		a.mu.Unlock()
		return v.v[user], nil
	}
	a.mu.Unlock()
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	members, cursor := map[string]bool{}, ""
	for page := 0; ; page++ {
		if page >= maxMemberPages {
			return false, errAPI
		}
		params := url.Values{"channel": {channel}, "limit": {"1000"}}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		doc, e := a.client.Call(c, "conversations.members", params)
		if e != nil {
			return false, e
		}
		list, _ := doc["members"].([]any)
		for _, m := range list {
			members[str(m)] = true
		}
		meta, _ := doc["response_metadata"].(map[string]any)
		if cursor = str(meta["next_cursor"]); cursor == "" {
			break
		}
	}
	a.mu.Lock()
	if len(a.member) >= maxAccessCache/8 {
		a.member = map[string]cached[map[string]bool]{}
	}
	a.member[channel] = cached[map[string]bool]{members, time.Now()}
	a.mu.Unlock()
	return members[user], nil
}
