package slack

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/coder/websocket"
	"net/url"
	"strings"
	"time"
)

func SocketURL(raw string) error {
	if strings.ContainsAny(raw, "\\ \t\r\n#") {
		return pluginapi.ErrInvalid
	}
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "wss" || !strings.HasSuffix(u.Hostname(), ".slack.com") || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return pluginapi.ErrInvalid
	}
	return nil
}
func (s *Session) listen(ctx context.Context, sink pluginapi.EventSink) error {
	b, e := s.client.get(ctx, "POST", "https://slack.com/api/apps.connections.open", s.appToken, maxJSON, false)
	if e != nil {
		if ctx.Err() == nil {
			s.live.fail(pluginapi.LiveFailure{Text: "ChatKeeper could not reach Slack to open the live connection. Check this computer's internet connection."})
		}
		return e
	}
	doc, e := parse(b)
	if e != nil {
		code := "unexpected_answer"
		var api apiError
		if errors.As(e, &api) {
			code = api.code
		}
		s.live.fail(LiveFailure(code, s.team, s.app))
		return e
	}
	rawURL := str(doc["url"])
	if e = SocketURL(rawURL); e != nil {
		s.live.fail(pluginapi.LiveFailure{Text: "Slack gave an address ChatKeeper cannot use for the live connection."})
		return e
	}
	conn, _, e := websocket.Dial(ctx, rawURL, &websocket.DialOptions{HTTPClient: s.client.http})
	if e != nil {
		if ctx.Err() == nil {
			s.live.fail(pluginapi.LiveFailure{Text: "ChatKeeper could not open the live connection to Slack. Check this computer's internet connection."})
		}
		return errAPI
	}
	defer conn.CloseNow()
	key := runtimeKey(s.client.token, s.appToken)
	liveConnections.Store(key, s)
	defer liveConnections.CompareAndDelete(key, s)
	defer s.live.set(false, "The Socket Mode connection closed; reconnecting.")
	conn.SetReadLimit(maxJSON)
	sink(pluginapi.Event{Kind: "backfill"})
	for {
		_, raw, e := conn.Read(ctx)
		if e != nil {
			return errAPI
		}
		var envelope map[string]json.RawMessage
		if json.Unmarshal(raw, &envelope) != nil {
			continue
		}
		var ident string
		if json.Unmarshal(envelope["envelope_id"], &ident) == nil && ident != "" {
			ack, _ := json.Marshal(map[string]string{"envelope_id": ident})
			ackCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			e = conn.Write(ackCtx, websocket.MessageText, ack)
			cancel()
			if e != nil {
				return errAPI
			}
		}
		var kind string
		_ = json.Unmarshal(envelope["type"], &kind)
		if kind == "disconnect" {
			return nil
		}
		if kind == "hello" {
			// Slack routes events to a connection only once it said hello,
			// so the connection counts as open from here.
			s.live.set(true, "")
			if s.ready != nil {
				s.ready()
			}
			continue
		}
		if kind == "interactive" {
			// Confirmation clicks have their own queue: the step pool may be
			// full, and an acknowledged click must never be lost.
			s.queueClick(ctx, envelope["payload"])
			continue
		}
		if kind != "events_api" {
			continue
		}
		var payload struct {
			TeamID string            `json:"team_id"`
			Event  pluginapi.Message `json:"event"`
		}
		if json.Unmarshal(envelope["payload"], &payload) != nil || payload.TeamID != s.team {
			continue
		}
		if str(payload.Event["type"]) == "function_executed" {
			executedSteps.Store(key, time.Now())
			s.spawnStep(ctx, payload.Event)
			continue
		}
		if s.stepsOnly {
			// Capture is stopped; its next full check finds what happened.
			continue
		}
		event := Event(payload.Event)
		if event.Kind == "reaction" && s.triggers[baseReaction(str(payload.Event["reaction"]))] {
			event = s.reactionRoot(ctx, event)
		}
		if event.Kind != "" {
			sink(event)
		}
	}
}
func (s *Session) Start(ctx context.Context, sink pluginapi.EventSink) error {
	if s.appToken == "" {
		return pluginapi.ErrUnsupported
	}
	// Recovery (load, re-arm, expire) finishes before any event is read, so
	// a new confirmation can never overwrite records not yet loaded.
	s.recoverPending(context.WithoutCancel(ctx))
	go s.sweepTokens(ctx)
	delay := time.Second
	for ctx.Err() == nil {
		e := s.listen(ctx, sink)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e == nil {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 30*time.Second)
	}
	return ctx.Err()
}

// ListenActions is pluginapi.ActionListener: the Socket Mode connection kept
// open while ChatKeeper has capture stopped for a delete. Slack fails a step
// it cannot deliver with "Function failed to execute", so steps and
// confirmation clicks keep arriving here; every other event is dropped
// unread, and nothing is read from Slack on its behalf. ready is called each
// time Slack's hello arrives on a connection.
func (s *Session) ListenActions(ctx context.Context, ready func()) error {
	if s.actions == nil {
		return pluginapi.ErrUnsupported
	}
	s.stepsOnly, s.ready = true, ready
	return s.Start(ctx, func(pluginapi.Event) bool { return false })
}

// reactionRoot maps a trigger reaction on a thread reply to its root so the
// runtime can archive the thread. Slack's reaction events name only the
// reacted message; on lookup failure the event is passed through unchanged.
func (s *Session) reactionRoot(ctx context.Context, event pluginapi.Event) pluginapi.Event {
	root, e := s.threadRoot(ctx, event.Channel, event.RootTS)
	if e != nil || root == event.RootTS {
		return event
	}
	return pluginapi.Event{Channel: event.Channel, RootTS: root, Kind: event.Kind, ItemTS: event.RootTS}
}
