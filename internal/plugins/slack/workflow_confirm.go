package slack

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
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
)

type pendingStep struct {
	team, actor  string
	channel, ts  string
	req          pluginapi.ActionRequest
	complete     pluginapi.ActionComplete
	dispatch     pluginapi.ActionDispatcher
	client       *Client
	timer        *time.Timer
	confirmLabel string
}

// pending outlives sessions: a click may arrive on a reconnected session.
var pending = struct {
	sync.Mutex
	m map[string]*pendingStep
}{m: map[string]*pendingStep{}}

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
	return p
}

// confirming wraps a step's completion: a ConfirmError from the host turns
// into a confirmation request instead of a failure.
func (s *Session) confirming(req pluginapi.ActionRequest, complete pluginapi.ActionComplete) pluginapi.ActionComplete {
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
		if e := s.askConfirmation(ctx, req, complete, c.Prompt); e != nil {
			complete(ctx, pluginapi.ActionResult{}, e)
		}
	}
}

func threadURL(k pluginapi.Key) string {
	return "https://slack.com/archives/" + url.PathEscape(k.Channel) + "/p" + strings.ReplaceAll(k.RootTS, ".", "")
}

func (s *Session) askConfirmation(ctx context.Context, req pluginapi.ActionRequest, complete pluginapi.ActionComplete, prompt string) error {
	if !id(req.Actor, "user") {
		return errors.New("this step needs a person to confirm it: set the step's Person to the person who reacted")
	}
	var raw [16]byte
	if _, e := rand.Read(raw[:]); e != nil {
		return errors.New("could not start the confirmation")
	}
	nonce := hex.EncodeToString(raw[:])
	p := &pendingStep{team: s.team, actor: req.Actor, req: req, complete: complete, dispatch: s.actions, client: s.client, confirmLabel: "Confirm"}
	if req.Action == pluginapi.ActionDeleteThread {
		p.confirmLabel = "Delete thread"
	}
	pending.Lock()
	if len(pending.m) >= maxPending {
		pending.Unlock()
		return errors.New("too many steps are waiting for confirmation; try again later")
	}
	pending.m[nonce] = p
	p.timer = time.AfterFunc(confirmWait, func() {
		if q := takePending(nonce, nil); q != nil {
			c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			q.update(c, "This request expired without confirmation. Run the workflow again if you still want it.")
			q.complete(c, pluginapi.ActionResult{}, errors.New("the person did not confirm within 10 minutes; nothing was done"))
		}
	})
	pending.Unlock()

	what := "*A workflow asks ChatKeeper to " + prompt + "* (<" + threadURL(req.Thread) + "|this thread>)."
	if req.Thread.Channel == "" {
		what = "*A workflow asks ChatKeeper to " + prompt + ".*"
	}
	text := what + "\nYou were named as the person running it. Only confirm if you started this workflow."
	style := "primary"
	if req.Action == pluginapi.ActionDeleteThread {
		style = "danger"
	}
	blocks := []any{
		map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}},
		map[string]any{"type": "actions", "block_id": "chatkeeper_confirm", "elements": []any{
			map[string]any{"type": "button", "action_id": confirmAction, "value": nonce, "style": style, "text": map[string]any{"type": "plain_text", "text": p.confirmLabel}},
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
	p.channel, p.ts = str(doc["channel"]), str(doc["ts"])
	pending.Unlock()
	return nil
}

// update replaces the confirmation message so its buttons cannot be reused.
func (p *pendingStep) update(ctx context.Context, text string) {
	pending.Lock()
	channel, ts := p.channel, p.ts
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
		return p.team == ev.Team.ID && p.actor == ev.User.ID && p.channel != "" && p.channel == ev.Container.ChannelID && p.ts == ev.Container.MessageTS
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
	req := p.req
	req.VerifiedActor = ev.User.ID
	if p.dispatch == nil {
		p.complete(c, pluginapi.ActionResult{}, errors.New("workflow steps are turned off"))
		return
	}
	p.dispatch.Dispatch(req, s.confirming(req, p.complete))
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
	public map[string]cached[bool]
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
	return &stepAccess{client: c, public: map[string]cached[bool]{}, member: map[string]cached[map[string]bool]{}}
}

// Public is true only for a channel every full member can read.
func (a *stepAccess) Public(ctx context.Context, channel string) (bool, error) {
	if !id(channel, "channel") {
		return false, nil
	}
	a.mu.Lock()
	if v, ok := a.public[channel]; ok && time.Since(v.at) < accessTTL {
		a.mu.Unlock()
		return v.v, nil
	}
	a.mu.Unlock()
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	doc, e := a.client.Call(c, "conversations.info", url.Values{"channel": {channel}})
	if e != nil {
		return false, e
	}
	ch, _ := doc["channel"].(map[string]any)
	if ch == nil || str(ch["id"]) != channel {
		return false, errAPI
	}
	flag := func(k string) bool { b, _ := ch[k].(bool); return b }
	public := strings.HasPrefix(channel, "C") && !flag("is_private") && !flag("is_im") && !flag("is_mpim") && !flag("is_group")
	a.mu.Lock()
	if len(a.public) >= maxAccessCache {
		a.public = map[string]cached[bool]{}
	}
	a.public[channel] = cached[bool]{public, time.Now()}
	a.mu.Unlock()
	return public, nil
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
