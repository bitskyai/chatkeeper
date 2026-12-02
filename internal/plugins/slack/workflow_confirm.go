package slack

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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

// pendingRecord is what survives a restart. It holds no token: the step's
// workflow token (xwfp-) is sealed into the credential store (Env.Vault)
// under tokenName(nonce) and deleted once the step leaves the waiting list.
// Without a vault entry a recovered step is completed with the bot token.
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
	vault    pluginapi.Vault
	// queued marks a click waiting in clickQueue (one per confirmation).
	queued bool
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
	// The completer holds the token in memory from here on.
	forgetToken(p.vault, p.rec.Team, nonce, p.client)
	return p
}

// tokenName is the vault entry holding a waiting step's sealed token.
func tokenName(team, nonce string) string { return tokenPrefix(team) + nonce }

// tokenPrefix is the vault key prefix of one workspace's sealed workflow
// tokens. The vault and the pending map are shared by every workspace, so a
// session reconciles only keys under its own team's prefix.
func tokenPrefix(team string) string { return "wftoken_" + team + "_" }

// sweepEvery is how often orphaned tokens (a failed delete, a crash) are retried.
const sweepEvery = 10 * time.Minute

// sealMu orders sealing a token against reconcileTokens, so a token saved a
// moment before its pending record exists is never taken for an orphan.
var sealMu sync.Mutex

// reconcileTokens deletes this workspace's vault tokens whose step is not
// waiting. It runs only once the session's pending file has been loaded
// (an unreadable file leaves the records unknown, so nothing is an orphan);
// failures are logged and retried by the next sweep.
func (s *Session) reconcileTokens() {
	if s.vault == nil {
		return
	}
	file := s.pendingPath()
	sealMu.Lock()
	defer sealMu.Unlock()
	pending.Lock()
	loaded := file == "" || pending.recovered[file]
	live := map[string]bool{}
	for nonce, p := range pending.m {
		if p.file == file && p.rec.Team == s.team {
			live[tokenName(s.team, nonce)] = true
		}
	}
	pending.Unlock()
	if !loaded {
		return
	}
	prefix := tokenPrefix(s.team)
	names, e := s.vault.List(prefix)
	if e != nil {
		if s.client != nil && s.client.log != nil {
			s.client.log.Warn("workflow tokens not listed; will retry", "error", e.Error())
		}
		return
	}
	for _, name := range names {
		if live[name] || !strings.HasPrefix(name, prefix) {
			continue
		}
		if e := s.vault.Delete(name); e != nil && s.client != nil && s.client.log != nil {
			s.client.log.Warn("orphaned workflow token not removed; will retry", "error", e.Error())
		}
	}
}

// sweepTokens retries loading an unreadable pending file and reconciling
// until ctx ends.
func (s *Session) sweepTokens(ctx context.Context) {
	if s.vault == nil {
		return
	}
	t := time.NewTicker(sweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.recoverPending(ctx)
			s.reconcileTokens()
		}
	}
}

func forgetToken(v pluginapi.Vault, team, nonce string, c *Client) {
	if v == nil {
		return
	}
	if e := v.Delete(tokenName(team, nonce)); e != nil && c != nil && c.log != nil {
		c.log.Warn("workflow token not removed from the credential store", "error", e.Error())
	}
}

// sealKey derives the AES key protecting saved workflow tokens from the bot
// token, so a copied credential store entry alone does not reveal them.
func sealKey(bot string) []byte {
	k := sha256.Sum256([]byte("chatkeeper workflow token v1\x00" + bot))
	return k[:]
}

// sealToken encrypts token with AES-GCM bound to the step's execution id.
func sealToken(bot, execution, token string) (string, error) {
	block, e := aes.NewCipher(sealKey(bot))
	if e != nil {
		return "", e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return "", e
	}
	iv := make([]byte, gcm.NonceSize())
	if _, e = rand.Read(iv); e != nil {
		return "", e
	}
	return base64.RawURLEncoding.EncodeToString(gcm.Seal(iv, iv, []byte(token), []byte(execution))), nil
}

func openToken(bot, execution, sealed string) (string, bool) {
	raw, e := base64.RawURLEncoding.DecodeString(sealed)
	if e != nil {
		return "", false
	}
	block, e := aes.NewCipher(sealKey(bot))
	if e != nil {
		return "", false
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil || len(raw) < gcm.NonceSize() {
		return "", false
	}
	plain, e := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], []byte(execution))
	if e != nil || !validToken(string(plain), "xwfp-") {
		return "", false
	}
	return string(plain), true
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
// marked expired. Start runs it to completion before reading any event, and
// loading merges into pending under its lock, so no save can drop a record
// that was not loaded yet.
func (s *Session) recoverPending(ctx context.Context) {
	file := s.pendingPath()
	if file == "" {
		return
	}
	s.initSteps()
	pending.Lock()
	if pending.recovered[file] {
		pending.Unlock()
		return
	}
	// Marked only after a successful load: an unreadable file is retried
	// (by the sweep or the next confirmation) and nothing is reconciled
	// until then.
	expired, readable := s.loadPendingLocked(file)
	if readable {
		pending.recovered[file] = true
	}
	pending.Unlock()
	if readable {
		// Tokens left by a crash or a failed delete have no live record.
		s.reconcileTokens()
	}
	var wg sync.WaitGroup
	for _, nonce := range expired {
		wg.Add(1)
		go func() {
			defer wg.Done()
			expirePending(nonce, "the confirmation expired while ChatKeeper was restarting; nothing was done")
		}()
	}
	wg.Wait()
}

// loadPendingLocked merges file's records into pending and returns the
// nonces to expire. The caller holds pending.
func (s *Session) loadPendingLocked(file string) ([]string, bool) {
	b, e := os.ReadFile(file)
	if e != nil {
		// A missing file means nothing is waiting; any other error means
		// the records are unknown, so no token is called an orphan.
		return nil, os.IsNotExist(e)
	}
	var doc struct {
		Pending []pendingRecord `json:"pending"`
	}
	if json.Unmarshal(b, &doc) != nil {
		if s.client.log != nil {
			s.client.log.Warn("workflow confirmations unreadable; ignored")
		}
		return nil, false
	}
	expired := []string{}
	for _, r := range doc.Pending {
		if !executionPattern.MatchString(r.Execution) || len(r.Nonce) != 32 || pending.m[r.Nonce] != nil || r.Team != s.team || !id(r.Actor, "user") {
			if len(r.Nonce) == 32 && pending.m[r.Nonce] == nil {
				forgetToken(s.vault, s.team, r.Nonce, s.client)
			}
			continue
		}
		token := s.client.token
		if s.vault != nil {
			if sealed, e := s.vault.Get(tokenName(s.team, r.Nonce)); e == nil && sealed != "" {
				if t, ok := openToken(s.client.token, r.Execution, sealed); ok {
					token = t
				}
			}
		}
		p := &pendingStep{rec: r, access: s.access, complete: s.stepCompleter(r.Execution, token), dispatch: s.actions, client: s.client, file: file, vault: s.vault}
		pending.m[r.Nonce] = p
		if left := r.Deadline.Sub(now()); left <= 0 || r.DMChannel == "" || s.actions == nil {
			expired = append(expired, r.Nonce)
		} else {
			armLocked(p, left)
		}
	}
	savePendingLocked(file, s.client)
	return expired, true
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
	// token is the step's workflow token (xwfp-), "" when only the bot
	// token is known. It is sealed into the vault while the step waits.
	token string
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
	// Records saved by an earlier run must be loaded before this one is
	// saved (Start already did this; a no-op then).
	s.recoverPending(ctx)
	// Fail closed while the file is unreadable: saving would overwrite the
	// records in it, and the next reconcile would delete their tokens.
	if file := s.pendingPath(); file != "" {
		pending.Lock()
		loaded := pending.recovered[file]
		pending.Unlock()
		if !loaded {
			return errors.New("ChatKeeper can't read the confirmations it saved earlier, so it will not start another. Open " + pluginapi.PageHome + " to see why, then run the workflow again")
		}
	}
	// The sealed token and its pending record appear together as far as
	// reconcileTokens can tell.
	sealMu.Lock()
	if s.vault != nil && meta.token != "" {
		sealed, e := sealToken(s.client.token, meta.execution, meta.token)
		if e == nil {
			e = s.vault.Set(tokenName(s.team, nonce), sealed)
		}
		if e != nil && s.client.log != nil {
			s.client.log.Warn("workflow token not saved; a restart completes this step with the bot token", "error", e.Error())
		}
	}
	rec := pendingRecord{Nonce: nonce, Execution: meta.execution, Workflow: meta.workflow, Team: s.team, Actor: req.Actor, Action: req.Action, Channel: req.Thread.Channel, RootTS: req.Thread.RootTS, Query: req.Query, Format: req.Format, Folder: req.Folder, Limit: req.Limit, OutputLimit: req.OutputLimit, Deadline: now().Add(confirmWait)}
	p := &pendingStep{rec: rec, access: req.Access, complete: complete, dispatch: s.actions, client: s.client, file: s.pendingPath(), vault: s.vault}
	pending.Lock()
	if len(pending.m) >= maxPending {
		pending.Unlock()
		forgetToken(s.vault, s.team, nonce, s.client)
		sealMu.Unlock()
		return errors.New("too many steps are waiting for confirmation; try again later")
	}
	pending.m[nonce] = p
	armLocked(p, confirmWait)
	savePendingLocked(p.file, p.client)
	pending.Unlock()
	sealMu.Unlock()

	if req.Action == pluginapi.ActionDeleteThread {
		prompt += " from Slack"
	}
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
		return errors.New("could not send the confirmation message to the step's person; open " + pluginapi.PageSettings + " in ChatKeeper and update the app in Slack, then run the workflow again")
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
	p.dispatch.Dispatch(req, s.confirming(req, stepMeta{execution: p.rec.Execution, workflow: p.rec.Workflow}, p.complete))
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
	return a.MemberNow(ctx, user, channel)
}

// MemberNow is Member without the cache; its answer refreshes the cache.
func (a *stepAccess) MemberNow(ctx context.Context, user, channel string) (bool, error) {
	if !id(user, "user") || !id(channel, "channel") {
		return false, nil
	}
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

// clickQueue carries confirmation clicks off the Socket Mode reader on its
// own workers, never through the step pool: an acknowledged Confirm or Cancel
// is never dropped. The reader admits only a click on a waiting confirmation
// by its own person, and at most one per confirmation (pendingStep.queued),
// so the queue never holds more than maxPending clicks and sending to it
// never blocks.
var clickQueue = struct {
	once sync.Once
	ch   chan clickJob
}{}

const clickWorkers = 2

type clickJob struct {
	s       *Session
	ctx     context.Context
	payload json.RawMessage
	nonce   string
}

func startClickWorkers() {
	clickQueue.once.Do(func() {
		clickQueue.ch = make(chan clickJob, maxPending)
		for i := 0; i < clickWorkers; i++ {
			go func() {
				for job := range clickQueue.ch {
					pending.Lock()
					if p := pending.m[job.nonce]; p != nil {
						p.queued = false
					}
					pending.Unlock()
					job.s.interaction(job.ctx, job.payload)
				}
			}()
		}
	})
}

// queueClick runs on the Socket Mode reader: it only parses and checks
// memory, then hands the click to the click workers.
func (s *Session) queueClick(ctx context.Context, payload json.RawMessage) {
	var ev blockActions
	if json.Unmarshal(payload, &ev) != nil || ev.Type != "block_actions" || ev.Team.ID != s.team || len(ev.Actions) != 1 {
		return
	}
	act := ev.Actions[0]
	if act.ActionID != confirmAction && act.ActionID != cancelAction {
		return
	}
	startClickWorkers()
	pending.Lock()
	defer pending.Unlock()
	p := pending.m[act.Value]
	if p == nil || p.rec.Actor != ev.User.ID || p.queued {
		return
	}
	select {
	case clickQueue.ch <- clickJob{s: s, ctx: context.WithoutCancel(ctx), payload: payload, nonce: act.Value}:
		p.queued = true
	default:
		// Unreachable while queued clicks <= maxPending. The record and its
		// buttons stay, so the person can click again.
		if s.client.log != nil {
			s.client.log.Warn("workflow confirmation click deferred: click queue full")
		}
	}
}
