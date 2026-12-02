// Package slacktest is a synthetic HTTP Web API and Socket Mode test server.
package slacktest

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/coder/websocket"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type request struct{ Method, Token string }

// Completion is one functions.completeSuccess or functions.completeError call.
type Completion struct {
	Method, Token string
	Body          map[string]any
}
type Server struct {
	server         *httptest.Server
	mu             sync.Mutex
	writeMu        sync.Mutex
	marked         bool
	replyMarked    bool
	reaction       string
	conn           *websocket.Conn
	conns          []*websocket.Conn
	sockets        int
	counts         map[string]int
	requests       []request
	acks, sequence int
	ctx            context.Context
	cancel         context.CancelFunc
	Overrides      map[string]func(http.ResponseWriter, *http.Request)
	thread         []map[string]any
	completions    []Completion
	posts          []Completion
	gates          map[string]chan struct{}
	slow           map[string][]time.Duration
	rejected       map[string]string
	refuseSocket   string
	silent         bool
}

// RefuseSocket makes apps.connections.open fail with code; "" accepts again.
func (s *Server) RefuseSocket(code string) {
	s.mu.Lock()
	s.refuseSocket = code
	s.mu.Unlock()
}

// RejectToken makes step completions with token fail with code (recorded).
func (s *Server) RejectToken(token, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rejected == nil {
		s.rejected = map[string]string{}
	}
	s.rejected[token] = code
}

// Override replaces method's answer while the server may be serving;
// writing Overrides directly is safe only before the first call.
func (s *Server) Override(method string, h func(http.ResponseWriter, *http.Request)) {
	s.mu.Lock()
	s.Overrides[method] = h
	s.mu.Unlock()
}

// Hold makes calls to method wait until release is called.
func (s *Server) Hold(method string) (release func()) {
	ch := make(chan struct{})
	s.mu.Lock()
	if s.gates == nil {
		s.gates = map[string]chan struct{}{}
	}
	s.gates[method] = ch
	s.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// Slow makes the next n calls to method answer only after d (or when the
// server closes): Slack asking to wait, or a slow read.
func (s *Server) Slow(method string, n int, d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slow == nil {
		s.slow = map[string][]time.Duration{}
	}
	for range n {
		s.slow[method] = append(s.slow[method], d)
	}
}

// Posts returns chat.postMessage, chat.update and reactions.add calls (Method, Token, Body).
func (s *Server) Posts() []Completion {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Completion{}, s.posts...)
}

// EmitInteractive sends one interactive (block_actions) envelope.
func (s *Server) EmitInteractive(payload map[string]any) {
	s.mu.Lock()
	c := s.conn
	s.sequence++
	seq := s.sequence
	s.mu.Unlock()
	if c == nil {
		return
	}
	b, _ := json.Marshal(map[string]any{"envelope_id": fmt.Sprintf("synthetic-%d", seq), "type": "interactive", "payload": payload})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	_ = c.Write(ctx, websocket.MessageText, b)
}

// Completions returns the workflow step results reported so far.
func (s *Server) Completions() []Completion {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Completion{}, s.completions...)
}

// SetThread replaces the synthetic thread: the first message is the root and
// the rest are its replies. Mark still adds the trigger reaction to the root.
func (s *Server) SetThread(messages ...map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.thread = messages
}

func New(t testing.TB) *Server {
	t.Helper()
	s := NewServer()
	t.Cleanup(s.Close)
	return s
}

// NewServer constructs the same synthetic API for standalone acceptance tools.
// The caller must call Close.
func NewServer() *Server {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{counts: map[string]int{}, ctx: ctx, cancel: cancel, Overrides: map[string]func(http.ResponseWriter, *http.Request){}}
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))

	return s
}

// Close releases the fake API and its socket connection.
func (s *Server) Close() {
	s.cancel()
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		_ = c.CloseNow()
	}
	s.server.Close()
}

func (s *Server) Mark(v bool) { s.mu.Lock(); s.marked = v; s.mu.Unlock() }

// MarkReply puts the trigger reaction on the reply instead of the root.
func (s *Server) MarkReply(v bool) { s.mu.Lock(); s.replyMarked = v; s.mu.Unlock() }

// SetReaction changes the reaction name used by Mark and MarkReply.
func (s *Server) SetReaction(name string) { s.mu.Lock(); s.reaction = name; s.mu.Unlock() }
func (s *Server) Calls(method string) int { s.mu.Lock(); defer s.mu.Unlock(); return s.counts[method] }
func (s *Server) Acknowledgements() int   { s.mu.Lock(); defer s.mu.Unlock(); return s.acks }
func (s *Server) Connected() bool         { s.mu.Lock(); defer s.mu.Unlock(); return s.conn != nil }

// Sockets is how many Socket Mode connections were ever opened; Live is how
// many are open now. Events go to the newest open one, as Slack sends each
// event to one of an app's connections.
func (s *Server) Sockets() int { s.mu.Lock(); defer s.mu.Unlock(); return s.sockets }
func (s *Server) Live() int    { s.mu.Lock(); defer s.mu.Unlock(); return len(s.conns) }

type transport struct {
	target *url.URL
	base   http.RoundTripper
}

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "slack.com" && r.URL.Hostname() != "files.slack.com" && r.URL.Hostname() != "socket.slack.com" {
		return nil, fmt.Errorf("unexpected test host")
	}
	copy := r.Clone(r.Context())
	u := *r.URL
	u.Scheme = t.target.Scheme
	u.Host = t.target.Host
	copy.URL = &u
	copy.Host = t.target.Host
	return t.base.RoundTrip(copy)
}
func (s *Server) Client() *http.Client { return s.ClientTimeout(2 * time.Second) }

// ClientTimeout is Client with another bound on each request, for reads
// Slow makes longer than Client's.
func (s *Server) ClientTimeout(d time.Duration) *http.Client {
	u, _ := url.Parse(s.server.URL)
	return &http.Client{Transport: transport{target: u, base: http.DefaultTransport}, Timeout: d}
}
func (s *Server) Emit(team string, event map[string]any) {
	s.mu.Lock()
	c := s.conn
	s.sequence++
	seq := s.sequence
	s.mu.Unlock()
	if c == nil {
		return
	}
	b, _ := json.Marshal(map[string]any{"envelope_id": fmt.Sprintf("synthetic-%d", seq), "type": "events_api", "payload": map[string]any{"team_id": team, "event": event}})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	_ = c.Write(ctx, websocket.MessageText, b)
}

// EmitEverywhere sends one event, with event id, to every open connection,
// each in an envelope of its own: what Slack does when it sends an event
// again because no connection acknowledged it in time.
func (s *Server) EmitEverywhere(team, eventID string, event map[string]any) {
	s.mu.Lock()
	conns := append([]*websocket.Conn(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		s.mu.Lock()
		s.sequence++
		seq := s.sequence
		s.mu.Unlock()
		b, _ := json.Marshal(map[string]any{"envelope_id": fmt.Sprintf("synthetic-%d", seq), "type": "events_api", "payload": map[string]any{"team_id": team, "event_id": eventID, "event": event}})
		s.writeMu.Lock()
		ctx, cancel := context.WithTimeout(s.ctx, time.Second)
		_ = c.Write(ctx, websocket.MessageText, b)
		cancel()
		s.writeMu.Unlock()
	}
}

func (s *Server) Disconnect() {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		_ = c.CloseNow()
	}
}

// DisconnectOldest closes the open connection opened first.
func (s *Server) DisconnectOldest() {
	s.mu.Lock()
	var c *websocket.Conn
	if len(s.conns) > 0 {
		c = s.conns[0]
	}
	s.mu.Unlock()
	if c != nil {
		_ = c.CloseNow()
	}
}

// SilentSocket makes apps.connections.open hand out sockets that never say
// hello while on is true.
func (s *Server) SilentSocket(on bool) { s.mu.Lock(); s.silent = on; s.mu.Unlock() }

func (s *Server) AssertCredentials(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.requests {
		want := "Bearer xoxb-synthetic"
		if r.Method == "apps.connections.open" {
			want = "Bearer xapp-synthetic"
		}
		if strings.HasPrefix(r.Method, "functions.") {
			want = "Bearer xwfp-synthetic"
		}
		if r.Token != want {
			t.Errorf("wrong credential for %s", r.Method)
		}
	}
}
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/socket" {
		c, e := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if e != nil {
			return
		}
		s.mu.Lock()
		s.conn = c
		s.conns = append(s.conns, c)
		s.sockets++
		s.mu.Unlock()
		s.writeMu.Lock()
		// The hello names the app; ?app= lets tests simulate another app's
		// token and ?app=none a hello without an app id.
		app := r.URL.Query().Get("app")
		if app == "" {
			app = "AFIXTURE"
		}
		info := map[string]any{"app_id": app}
		if app == "none" {
			info = map[string]any{}
		}
		// ?hello=none opens the socket but never says hello.
		if r.URL.Query().Get("hello") != "none" {
			hello, _ := json.Marshal(map[string]any{"type": "hello", "num_connections": 1, "connection_info": info})
			_ = c.Write(s.ctx, websocket.MessageText, hello)
		}
		s.writeMu.Unlock()
		defer func() {
			s.mu.Lock()
			for i, open := range s.conns {
				if open == c {
					s.conns = append(s.conns[:i:i], s.conns[i+1:]...)
					break
				}
			}
			// The newest connection still open takes over.
			s.conn = nil
			if n := len(s.conns); n > 0 {
				s.conn = s.conns[n-1]
			}
			s.mu.Unlock()
			_ = c.CloseNow()
		}()
		for {
			_, b, e := c.Read(s.ctx)
			if e != nil {
				return
			}
			var ack map[string]any
			if json.Unmarshal(b, &ack) == nil && ack["envelope_id"] != nil {
				s.mu.Lock()
				s.acks++
				s.mu.Unlock()
			}
		}
	}
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	if r.URL.Path == "/file" {
		method = "download"
	}
	s.mu.Lock()
	s.counts[method]++
	s.requests = append(s.requests, request{method, r.Header.Get("Authorization")})
	marked, replyMarked, reaction, thread := s.marked, s.replyMarked, s.reaction, s.thread
	s.mu.Unlock()
	if reaction == "" {
		reaction = "white_check_mark"
	}
	s.mu.Lock()
	gate := s.gates[method]
	var delay time.Duration
	if q := s.slow[method]; len(q) > 0 {
		delay, s.slow[method] = q[0], q[1:]
	}
	s.mu.Unlock()
	if gate != nil {
		<-gate
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-s.ctx.Done():
		}
	}
	s.mu.Lock()
	override := s.Overrides[method]
	s.mu.Unlock()
	if override != nil {
		override(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-OAuth-Scopes", "channels:history,channels:read,groups:history,groups:read,reactions:read,users:read,files:read")
	root := map[string]any{"ts": "100.000001", "user": "UOWNER", "text": "Synthetic root <@UMENTION>", "reply_count": 1, "files": []any{map[string]any{"id": "FFILE", "name": "fixture.bin", "size": 5, "url_private": "https://files.slack.com/file"}}}
	if marked {
		root["reactions"] = []any{map[string]any{"name": reaction, "count": 1, "users": []string{"UOWNER"}}}
	}
	reply := map[string]any{"ts": "101.000001", "thread_ts": "100.000001", "user": "UAUTHOR", "text": "Synthetic reply"}
	if replyMarked {
		reply["reactions"] = []any{map[string]any{"name": reaction, "count": 1, "users": []string{"UOWNER"}}}
	}
	all := []any{root, reply}
	if len(thread) > 0 {
		root = map[string]any{}
		for k, v := range thread[0] {
			root[k] = v
		}
		root["reply_count"] = len(thread) - 1
		if marked {
			root["reactions"] = []any{map[string]any{"name": reaction, "count": 1, "users": []string{"UOWNER"}}}
		}
		all = []any{root}
		for _, m := range thread[1:] {
			all = append(all, m)
		}
	}
	doc := map[string]any{"ok": true}
	switch method {
	case "auth.test":
		doc["team_id"] = "TFIXTURE"
		doc["team"] = "Fixture"
		doc["user_id"] = "UBOT"
		doc["user"] = "fixturebot"
		doc["bot_id"] = "BFIXTURE"
	case "bots.info":
		doc["bot"] = map[string]any{"id": "BFIXTURE", "app_id": "AFIXTURE"}
	case "conversations.info":
		doc["channel"] = map[string]any{"id": r.URL.Query().Get("channel"), "name": "fixture", "is_member": r.URL.Query().Get("channel") == "CFIXTURE"}
	case "emoji.list":
		doc["emoji"] = map[string]any{"fixture_parrot": "https://emoji.slack-edge.com/TFIXTURE/fixture_parrot/0.png", "fixture_ok": "alias:white_check_mark"}
	case "users.conversations":
		doc["channels"] = []any{map[string]any{"id": "CFIXTURE", "name": "fixture", "context_team_id": "TFIXTURE"}}
	case "conversations.list":
		doc["channels"] = []any{map[string]any{"id": "CFIXTURE", "name": "fixture", "context_team_id": "TFIXTURE", "is_member": true}, map[string]any{"id": "COTHER", "name": "fixture-other", "context_team_id": "TFIXTURE"}}
	case "conversations.history":
		doc["messages"] = []any{root}
	case "conversations.replies":
		doc["messages"] = all
		if r.URL.Query().Get("limit") == "1" {
			s.mu.Lock()
			s.counts["conversations.replies/root"]++
			s.mu.Unlock()
			doc["messages"] = []any{root}
		}
	case "reactions.get":
		doc["type"] = "message"
		doc["channel"] = r.URL.Query().Get("channel")
		doc["message"] = root
		for _, m := range all[1:] {
			if m := m.(map[string]any); r.URL.Query().Get("timestamp") == m["ts"] {
				doc["message"] = m
			}
		}
	case "users.info":
		uid := r.URL.Query().Get("user")
		name := map[string]string{"UOWNER": "Fixture owner", "UAUTHOR": "Fixture author", "UMENTION": "Fixture mention"}[uid]
		if name == "" {
			doc["ok"] = false
			doc["error"] = "user_not_found"
		} else {
			doc["user"] = map[string]any{"id": uid, "profile": map[string]any{"display_name": name}}
		}
	case "users.list":
		doc["members"] = []any{map[string]any{"id": "UOWNER", "profile": map[string]any{"display_name": "Fixture owner"}}}
	case "chat.getPermalink":
		doc["permalink"] = "https://fixture.slack.com/archives/CFIXTURE/p100000001"
	case "apps.connections.open":
		if r.Method != "POST" {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		s.mu.Lock()
		refused, silent := s.refuseSocket, s.silent
		s.mu.Unlock()
		if refused != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": refused})
			return
		}
		doc["url"] = "wss://socket.slack.com/socket"
		if silent {
			doc["url"] = "wss://socket.slack.com/socket?hello=none"
		}
	case "conversations.members":
		doc["members"] = []any{"UOWNER", "UBOT"}
	case "chat.postMessage", "chat.update", "reactions.add", "reactions.remove", "conversations.join":
		var body map[string]any
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil {
			doc["ok"] = false
			doc["error"] = "invalid_arguments"
			break
		}
		s.mu.Lock()
		s.posts = append(s.posts, Completion{Method: method, Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), Body: body})
		n := len(s.posts)
		s.mu.Unlock()
		doc["channel"] = "DFIXTURE"
		doc["ts"] = fmt.Sprintf("2000000000.%06d", n)
		if method == "chat.update" {
			doc["ts"] = body["ts"]
		}
	case "functions.completeSuccess", "functions.completeError":
		var body map[string]any
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["function_execution_id"] == nil {
			doc["ok"] = false
			doc["error"] = "invalid_arguments"
			break
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		s.completions = append(s.completions, Completion{Method: method, Token: token, Body: body})
		code := s.rejected[token]
		s.mu.Unlock()
		if code != "" {
			doc["ok"] = false
			doc["error"] = code
		}
	case "download":
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("\x00test"))
		return
	default:
		doc["ok"] = false
		doc["error"] = "unknown_method"
	}
	_ = json.NewEncoder(w).Encode(doc)
}
