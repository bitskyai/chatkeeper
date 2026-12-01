package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The snapshot is the locally stored copy of what Slack said about a
// workspace. Pages read it and never Slack: Facts answers from the store
// however old a record is and at most asks for a refresh. Refreshes run
// here, in the background, one at a time per (workspace, kind) and at most
// once per "kept for" time, however many pages or tabs are open.

// factsVersion is the encoding of FactRecord.Data written here.
const factsVersion = 1

// keptFor is how long each kind is served before a refresh is asked for.
var keptFor = map[pluginapi.FactKind]time.Duration{
	pluginapi.FactIdentity: 10 * time.Minute,
	pluginapi.FactPlan:     6 * time.Hour,
	pluginapi.FactAdmin:    10 * time.Minute,
	pluginapi.FactPeople:   time.Hour,
	pluginapi.FactChannels: 5 * time.Minute,
	pluginapi.FactEmoji:    time.Hour,
	pluginapi.FactHealth:   2 * time.Minute,
}

// Health is the one kind kept for less than the table's time when that is
// cheap: a revoked token or a lost channel should show on Home within the
// minute. One check is two auth.test calls and one conversations.info per
// channel, so it is kept healthPerChannel for each channel it has to ask
// about, never less than healthSoonest and never more than keptFor's two
// minutes: at most ten channel calls a minute, whatever the workspace.
const (
	healthSoonest    = 20 * time.Second
	healthPerChannel = 6 * time.Second
)

// kept is how long this workspace's record of a kind is served.
func (s snapshot) kept(kind pluginapi.FactKind) time.Duration {
	if kind != pluginapi.FactHealth {
		return keptFor[kind]
	}
	channels := 1
	if !s.ws.AutoChannels {
		channels = min(len(s.ws.Channels), probeChannelLimit)
	}
	return min(max(healthSoonest, time.Duration(channels)*healthPerChannel), keptFor[kind])
}

// refused remembers, per token, when Slack last refused it outright, so the
// health record is read again at once instead of when its time is up.
var refused sync.Map

// tokenRefused notes that Slack refused token just now.
func tokenRefused(token string) {
	if token != "" {
		refused.Store(cooldownKey(token), factsNow())
	}
}

// refusedSince reports whether Slack refused one of the tokens after t.
func (s snapshot) refusedSince(t time.Time) bool {
	for _, name := range []string{"bot_token", "cleanup_token"} {
		if token := s.env.Credentials[name]; token != "" {
			if at, ok := refused.Load(cooldownKey(token)); ok && at.(time.Time).After(t) {
				return true
			}
		}
	}
	return false
}

// retryAfter is how long a kind whose refresh failed waits before the
// background tries again.
const retryAfter = time.Minute

// refreshTimeout bounds one refresh.
const refreshTimeout = 2 * time.Minute

var factsClock atomic.Pointer[func() time.Time]

// factsNow is the snapshot's clock.
func factsNow() time.Time {
	if f := factsClock.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

// SetClock replaces the clock the snapshot and the slow-down state read,
// for tests that move time. restore puts the previous one back. A wait
// measured on one clock means nothing on another, so every slow-down and
// refusal remembered so far is forgotten, both times.
func SetClock(clock func() time.Time) (restore func()) {
	old := factsClock.Swap(&clock)
	forgetWaits()
	return func() {
		factsClock.Store(old)
		forgetWaits()
	}
}

func forgetWaits() {
	for _, m := range []*sync.Map{&cooldowns, &slowdowns, &refused} {
		m.Range(func(k, _ any) bool { m.Delete(k); return true })
	}
}

// Every record is the envelope {"for":"<fingerprint>","v":<content>}: for
// names the token the answer was read with, so an answer never outlives
// its token. It is written and read by hand, so that telling whose a large
// record is does not mean decoding it.
func seal(token string, content []byte) json.RawMessage {
	if len(content) == 0 {
		content = []byte("null")
	}
	return json.RawMessage(sealPrefix(token) + string(content) + "}")
}

func sealPrefix(token string) string { return `{"for":"` + fingerprint(token) + `","v":` }

// unseal returns the content of a record read with token; false for
// another token's record.
func unseal(token string, data []byte) (json.RawMessage, bool) {
	prefix := sealPrefix(token)
	if len(data) <= len(prefix) || string(data[:len(prefix)]) != prefix || data[len(data)-1] != '}' {
		return nil, false
	}
	return json.RawMessage(data[len(prefix) : len(data)-1]), true
}

type identityFact struct {
	TeamID string `json:"team_id,omitempty"`
	Team   string `json:"team,omitempty"`
	UserID string `json:"user_id,omitempty"`
	BotID  string `json:"bot_id,omitempty"`
	AppID  string `json:"app_id,omitempty"`
	// Name is the app's name in this workspace, for telling a person how
	// to invite it.
	Name     string   `json:"name,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
	Rejected bool     `json:"rejected,omitempty"`
}

type planFact struct {
	// Plan is Slack's word: free, std, plus, enterprise, compliance.
	Plan string `json:"plan,omitempty"`
	// MissingScope: the app may not ask for the plan yet.
	MissingScope bool `json:"missing_scope,omitempty"`
}

type adminFact struct {
	Level  string `json:"level"`
	Name   string `json:"name,omitempty"`
	TeamID string `json:"team_id,omitempty"`
	UserID string `json:"user_id,omitempty"`
	Note   string `json:"note,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

type emojiFact struct {
	Custom  []pluginapi.Choice `json:"custom"`
	Message string             `json:"message,omitempty"`
}

// healthFact is what can break at any moment: a token Slack stops
// accepting, a channel the bot is removed from.
type healthFact struct {
	// Rejected: Slack refused the bot token. UserRejected: the user token.
	Rejected     bool                      `json:"rejected,omitempty"`
	UserRejected bool                      `json:"user_rejected,omitempty"`
	Missing      []pluginapi.ChannelStatus `json:"missing,omitempty"`
	NoChannels   bool                      `json:"no_channels,omitempty"`
}

// fingerprint names a token without being one.
func fingerprint(token string) string {
	if token == "" {
		return ""
	}
	return cooldownKey(token)[:16]
}

// kindToken is the token a kind is read with.
func kindToken(kind pluginapi.FactKind, env pluginapi.Env) string {
	if kind == pluginapi.FactAdmin {
		return env.Credentials["cleanup_token"]
	}
	return env.Credentials["bot_token"]
}

// memFacts keeps records for a caller that hands over no store.
type memFacts struct {
	mu      sync.Mutex
	records map[string]pluginapi.FactRecord
}

func (m *memFacts) Get(workspace string, kind pluginapi.FactKind) (pluginapi.FactRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.records[workspace+"\x00"+string(kind)]
	return r, ok
}
func (m *memFacts) Put(r pluginapi.FactRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.records == nil {
		m.records = map[string]pluginapi.FactRecord{}
	}
	m.records[r.Workspace+"\x00"+string(r.Kind)] = r
	return nil
}
func (m *memFacts) Forget(workspace string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, r := range m.records {
		if r.Workspace == workspace {
			delete(m.records, k)
		}
	}
	return nil
}

var ownFacts = &memFacts{}

// snapshot is one workspace's stored facts, as one call sees them.
type snapshot struct {
	ws    pluginapi.Workspace
	env   pluginapi.Env
	store pluginapi.FactStore
	id    string
}

func snapshotOf(ws pluginapi.Workspace, env pluginapi.Env) snapshot {
	s := snapshot{ws: ws, env: env, store: env.Facts, id: ws.ID}
	if s.store == nil {
		s.store = ownFacts
	}
	if s.id == "" {
		// Not a saved workspace: keep its facts under its token's name.
		s.id = "~token:" + fingerprint(env.Credentials["bot_token"])
	}
	return s
}

// usable reports whether there is a bot token to read with at all.
func (s snapshot) usable() bool { return validToken(s.env.Credentials["bot_token"], "xoxb-") }

// wanted reports whether a kind applies to this workspace.
func (s snapshot) wanted(kind pluginapi.FactKind) bool {
	switch kind {
	case pluginapi.FactAdmin:
		t := s.env.Credentials["cleanup_token"]
		return validToken(t, "xoxp-") || validToken(t, "xoxb-")
	}
	return true
}

// record is the stored record of a kind, when it was read with the token
// in use and in this encoding. v is its content.
func (s snapshot) record(kind pluginapi.FactKind) (rec pluginapi.FactRecord, v json.RawMessage, ok bool) {
	rec, found := s.store.Get(s.id, kind)
	if !found || rec.Version != factsVersion {
		return pluginapi.FactRecord{}, nil, false
	}
	v, mine := unseal(kindToken(kind, s.env), rec.Data)
	if !mine {
		return pluginapi.FactRecord{}, nil, false
	}
	return rec, v, true
}

// load decodes a kind's content into dst; false when there is none yet.
func (s snapshot) load(kind pluginapi.FactKind, dst any) bool {
	rec, v, ok := s.record(kind)
	if !ok || rec.FetchedAt.IsZero() || string(v) == "null" {
		return false
	}
	return json.Unmarshal(v, dst) == nil
}

// stale reports whether a kind is past its "kept for" time (or was never read).
func (s snapshot) stale(kind pluginapi.FactKind) bool {
	rec, _, ok := s.record(kind)
	if !ok || rec.FetchedAt.IsZero() || factsNow().Sub(rec.FetchedAt) >= s.kept(kind) {
		return true
	}
	return kind == pluginapi.FactHealth && s.refusedSince(rec.FetchedAt)
}

// unread reports whether a kind was never read and never failed: the only
// time anyone waits for a refresh they did not ask for.
func (s snapshot) unread(kind pluginapi.FactKind) bool {
	_, _, ok := s.record(kind)
	return !ok
}

// flight is one refresh in progress; everyone who wants it waits on done.
type flight struct {
	done     chan struct{}
	err      error
	priority *flightPriority
}

type refresher struct {
	mu      sync.Mutex
	flights map[string]*flight
	// tried is when a refresh that then failed was started, so a kind that
	// keeps failing is asked for once per retryAfter, not once per page poll.
	tried map[string]time.Time
	wg    sync.WaitGroup
}

var refreshing = &refresher{flights: map[string]*flight{}, tried: map[string]time.Time{}}

// flightKey names one refresh: the store it writes to, the workspace, the
// kind and the token it reads with.
func flightKey(s snapshot, kind pluginapi.FactKind) string {
	return s.listKey(kind) + "\x00" + fingerprint(kindToken(kind, s.env))
}

// listKey names one record of one store.
func (s snapshot) listKey(kind pluginapi.FactKind) string {
	return fmt.Sprintf("%p\x00%s\x00%s", s.store, s.id, kind)
}

// start begins a refresh of one kind, or joins the one already running.
// The refresh does not end when the caller's request does.
func (r *refresher) start(ctx context.Context, s snapshot, kind pluginapi.FactKind) *flight {
	return r.startIf(ctx, s, kind, nil)
}

// startIf is start for a refresh nobody asked for by name: need is looked
// at again once no refresh is running, so a caller that saw an old record
// just before a refresh finished does not start a second one. It returns
// nil when there is nothing to wait for.
func (r *refresher) startIf(ctx context.Context, s snapshot, kind pluginapi.FactKind, need func() bool) *flight {
	key := flightKey(s, kind)
	r.mu.Lock()
	defer r.mu.Unlock()
	if f := r.flights[key]; f != nil {
		f.priority.promote(priorityOf(ctx))
		return f
	}
	if need != nil && !need() {
		return nil
	}
	fp := &flightPriority{gates: make(map[*budgetGate]int)}
	fp.value.Store(int32(priorityOf(ctx)))
	ctx = context.WithValue(ctx, flightPriorityKey{}, fp)
	f := &flight{done: make(chan struct{}), priority: fp}
	r.flights[key] = f
	r.tried[key] = factsNow()
	r.wg.Add(1)
	run, cancel := context.WithTimeout(withoutWaiting(context.WithoutCancel(ctx)), refreshTimeout)
	go func() {
		defer r.wg.Done()
		defer cancel()
		f.err = s.refresh(run, kind)
		r.mu.Lock()
		delete(r.flights, key)
		if f.err == nil {
			delete(r.tried, key)
		}
		r.mu.Unlock()
		close(f.done)
	}()
	return f
}

// ask starts a background refresh of a stale kind unless one is running,
// one was tried a moment ago, or Slack asked us to wait.
func (r *refresher) ask(ctx context.Context, s snapshot, kind pluginapi.FactKind) {
	key := flightKey(s, kind)
	r.mu.Lock()
	tried, was := r.tried[key]
	running := r.flights[key] != nil
	r.mu.Unlock()
	if running || was && factsNow().Sub(tried) < retryAfter || rateOf(s.env.Credentials["bot_token"]).Until.After(factsNow()) {
		return
	}
	r.startIf(withPriority(ctx, prioBackground), s, kind, func() bool { return s.stale(kind) })
}

// settle waits until no refresh is running (tests).
func (r *refresher) settle() { r.wg.Wait() }

// SettleFacts waits until no refresh is running, for tests that count calls.
func SettleFacts() { refreshing.settle() }

// refresh reads one kind from Slack and writes its record. On a failure the
// record keeps its last good content and says what went wrong.
func (s snapshot) refresh(ctx context.Context, kind pluginapi.FactKind) error {
	v, e := s.fetch(ctx, kind)
	rec := pluginapi.FactRecord{Workspace: s.id, Kind: kind, Version: factsVersion}
	if e != nil {
		if rateOf(s.env.Credentials["bot_token"]).Until.After(factsNow()) {
			//lint:ignore ST1005 shown to the user verbatim as a full sentence
			e = errors.New("Slack asked ChatKeeper to slow down; this will be read again shortly")
		}
		old, content, ok := s.record(kind)
		if ok {
			rec.FetchedAt = old.FetchedAt
		}
		rec.Data = seal(kindToken(kind, s.env), content)
		rec.Problem = pluginapi.Redact(e.Error(), s.env.Credentials["bot_token"], s.env.Credentials["cleanup_token"], s.env.Credentials["app_token"])
		_ = s.store.Put(rec)
		return e
	}
	content, _ := json.Marshal(v)
	rec.Data = seal(kindToken(kind, s.env), content)
	rec.FetchedAt = factsNow()
	built.Delete(s.listKey(kind))
	return s.store.Put(rec)
}

// fetch is the only place the snapshot calls Slack.
func (s snapshot) fetch(ctx context.Context, kind pluginapi.FactKind) (any, error) {
	bot := s.env.Credentials["bot_token"]
	c := NewClient(bot, s.env.HTTP)
	switch kind {
	case pluginapi.FactIdentity:
		me, scopes, e := authTest(ctx, c, bot)
		var api apiError
		if errors.As(e, &api) && rejectedCodes[api.code] {
			return identityFact{Rejected: true}, nil
		}
		if e != nil {
			return nil, errors.New("could not reach Slack to check the connection")
		}
		out := identityFact{Team: str(me["team"]), BotID: str(me["bot_id"])}
		if id(me["team_id"], "team") {
			out.TeamID = str(me["team_id"])
		}
		if id(me["user_id"], "user") {
			out.UserID = str(me["user_id"])
		}
		for scope := range scopes {
			out.Scopes = append(out.Scopes, scope)
		}
		sort.Strings(out.Scopes)
		if b := str(me["bot_id"]); b != "" {
			if doc, e := c.Call(ctx, "bots.info", url.Values{"bot": {b}}); e == nil {
				if info, _ := doc["bot"].(map[string]any); appPattern.MatchString(str(info["app_id"])) {
					out.AppID = str(info["app_id"])
					out.Name = str(info["name"])
				}
			}
		}
		return out, nil
	case pluginapi.FactPlan:
		// The bot token first; the user token when the bot may not ask.
		tokens := []string{bot}
		if user := s.env.Credentials["cleanup_token"]; validToken(user, "xoxp-") {
			tokens = append(tokens, user)
		}
		var last error
		for _, token := range tokens {
			plan, e := NewClient(token, s.env.HTTP).billingPlan(ctx)
			var api apiError
			switch {
			case e == nil:
				return planFact{Plan: plan}, nil
			case errors.As(e, &api):
				// Slack answered, and the answer is no: the plan stays unknown
				// until the app is updated.
				last = nil
			default:
				last = errors.New("could not reach Slack to read the plan")
			}
		}
		if last != nil {
			return nil, last
		}
		return planFact{MissingScope: true}, nil
	case pluginapi.FactAdmin:
		access := liveDeleteAccess(ctx, s.ws, s.env, s.env.Credentials["cleanup_token"])
		if access.Level == "none" && strings.HasPrefix(access.Fix, "cannot reach Slack") {
			return nil, errors.New("could not reach Slack to check the User OAuth Token")
		}
		return adminFact{Level: access.Level, Name: access.Name, TeamID: access.Who.TeamID, UserID: access.Who.UserID, Note: access.Note, Fix: access.Fix}, nil
	case pluginapi.FactPeople:
		members, e := fetchMembers(ctx, c)
		if e != nil {
			return nil, e
		}
		return members, nil
	case pluginapi.FactChannels:
		res, e := setupChannels(ctx, nil, nil, s.env)
		if e != nil {
			return nil, errors.New("could not load the channel list from Slack")
		}
		out := []pluginapi.Choice{}
		for _, ch := range res.Choices {
			if ch.ID != "auto" {
				out = append(out, ch)
			}
		}
		return out, nil
	case pluginapi.FactEmoji:
		custom, e := customEmoji(ctx, c)
		var api apiError
		switch {
		case e == nil:
			return emojiFact{Custom: custom}, nil
		case errors.As(e, &api) && api.code == "missing_scope":
			return emojiFact{Message: "Custom workspace emoji need the optional emoji:read permission. Standard emoji are listed; you can still type a custom name."}, nil
		case errors.As(e, &api) || errors.Is(e, pluginapi.ErrInvalid):
			return emojiFact{Message: "Custom workspace emoji could not be loaded. You can still type a custom name."}, nil
		}
		return nil, errors.New("custom workspace emoji could not be loaded")
	case pluginapi.FactHealth:
		out := healthFact{}
		if _, e := c.Call(ctx, "auth.test", nil); e != nil {
			var api apiError
			if errors.As(e, &api) && rejectedCodes[api.code] {
				return healthFact{Rejected: true}, nil
			}
			return nil, errors.New("could not reach Slack to check the connection")
		}
		if user := s.env.Credentials["cleanup_token"]; validToken(user, "xoxp-") {
			var api apiError
			if _, e := NewClient(user, s.env.HTTP).Call(ctx, "auth.test", nil); errors.As(e, &api) && rejectedCodes[api.code] {
				out.UserRejected = true
			}
		}
		if s.ws.AutoChannels || len(s.ws.Channels) > 0 {
			h, e := liveHealth(ctx, s.ws, c)
			if e != nil {
				return nil, e
			}
			out.Missing, out.NoChannels = h.Missing, h.NoChannels
		}
		return out, nil
	}
	return nil, errors.New("unknown kind")
}

// built keeps the lists made from a record until the record changes, so a
// page poll does not decode every member again.
var built sync.Map

type builtList struct {
	at   time.Time
	self string
	list any
}

// list is the list made from a kind's record: made once per record, by
// make, from the record's content.
func (s snapshot) list(kind pluginapi.FactKind, make func(json.RawMessage) any) any {
	rec, v, ok := s.record(kind)
	if !ok || rec.FetchedAt.IsZero() {
		return nil
	}
	key := s.listKey(kind)
	identity := ""
	if kind == pluginapi.FactPeople {
		identity = strings.Join(s.self().ids(), "\x00")
	}
	if b, ok := built.Load(key); ok && b.(builtList).at.Equal(rec.FetchedAt) && b.(builtList).self == identity {
		return b.(builtList).list
	}
	list := make(v)
	built.Store(key, builtList{rec.FetchedAt, identity, list})
	return list
}

// self answers only from saved identity and workspace settings, never the network.
func (s snapshot) self() self {
	var fact identityFact
	s.load(pluginapi.FactIdentity, &fact)
	var raw map[string]any
	_ = json.Unmarshal(s.ws.Settings, &raw)
	out := self{}
	for _, v := range []string{fact.UserID, fact.BotID, fact.AppID, str(raw["app_id"])} {
		if v != "" {
			out[v] = true
		}
	}
	return out
}

func (s snapshot) people() []pluginapi.Person {
	out, _ := s.list(pluginapi.FactPeople, func(v json.RawMessage) any {
		var members []map[string]any
		_ = json.Unmarshal(v, &members)
		out := []pluginapi.Person{}
		me := s.self()
		for _, u := range members {
			if choice, ok := memberChoice(u, me); ok {
				out = append(out, personOf(choice))
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
		return out
	}).([]pluginapi.Person)
	return out
}

func (s snapshot) channels() []pluginapi.Choice {
	out, _ := s.list(pluginapi.FactChannels, func(v json.RawMessage) any {
		var out []pluginapi.Choice
		_ = json.Unmarshal(v, &out)
		return out
	}).([]pluginapi.Choice)
	return out
}

type emojiList struct {
	list    []pluginapi.Emoji
	message string
}

func (s snapshot) emoji() ([]pluginapi.Emoji, string) {
	out, _ := s.list(pluginapi.FactEmoji, func(v json.RawMessage) any {
		var fact emojiFact
		_ = json.Unmarshal(v, &fact)
		out := emojiList{message: fact.Message}
		for _, c := range append(fact.Custom, StandardEmoji()...) {
			out.list = append(out.list, emojiOf(c))
		}
		return out
	}).(emojiList)
	return out.list, out.message
}

// listKinds are the kinds a page shows as lists.
var listKinds = []pluginapi.FactKind{pluginapi.FactPeople, pluginapi.FactChannels, pluginapi.FactEmoji}

// facts answers from the stored records only. It never calls Slack; for a
// kind past its "kept for" time it asks the refresher, which works in the
// background.
func facts(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env) pluginapi.WorkspaceFacts {
	out := pluginapi.WorkspaceFacts{Plan: pluginapi.Plan{State: pluginapi.PlanUnknown}, FetchedAt: map[pluginapi.FactKind]time.Time{}, Problems: map[pluginapi.FactKind]string{}}
	s := snapshotOf(ws, env)
	if !s.usable() {
		out.Capabilities = capabilities(ctx, ws, env)
		return out
	}
	// The lists a page shows are waited for once, the first time ever, for
	// as long as the caller's context allows; everything else, and every
	// later read, is answered at once.
	s.awaitFirst(withPriority(ctx, prioUser), append([]pluginapi.FactKind{pluginapi.FactIdentity}, listKinds...)...)
	for _, kind := range pluginapi.FactKinds {
		if !s.wanted(kind) {
			continue
		}
		if s.stale(kind) {
			refreshing.ask(ctx, s, kind)
		}
		if rec, _, ok := s.record(kind); ok {
			if !rec.FetchedAt.IsZero() {
				out.FetchedAt[kind] = rec.FetchedAt
			}
			if rec.Problem != "" {
				out.Problems[kind] = rec.Problem
			}
		}
	}
	out.Self = s.self().ids()
	out.People = s.people()
	out.Channels = s.channels()
	var message string
	if out.Emoji, message = s.emoji(); message != "" && out.Problems[pluginapi.FactEmoji] == "" {
		out.Problems[pluginapi.FactEmoji] = message
	}
	out.Plan = s.plan()
	out.Capabilities = capabilities(ctx, ws, env)
	out.Rate = rateOf(env.Credentials["bot_token"])
	if userRate := rateOf(env.Credentials["cleanup_token"]); userRate.Until.After(out.Rate.Until) {
		out.Rate = userRate
	}
	return capturePace(ws, env, out)
}

// planNames are Slack's plan codes in Slack's words.
var planNames = map[string]string{"free": "Free", "std": "Pro", "plus": "Business+", "enterprise": "Enterprise", "compliance": "Enterprise"}

func (s snapshot) plan() pluginapi.Plan {
	var fact planFact
	if !s.load(pluginapi.FactPlan, &fact) {
		return pluginapi.Plan{State: pluginapi.PlanUnknown}
	}
	name, known := planNames[fact.Plan]
	switch {
	case !known:
		return pluginapi.Plan{State: pluginapi.PlanUnknown}
	case fact.Plan == "free":
		return pluginapi.Plan{State: pluginapi.PlanFree, Name: name}
	}
	return pluginapi.Plan{State: pluginapi.PlanPaid, Name: name}
}

// refresh is what a person asked for: it runs now, joins a refresh already
// running and returns when the record is written.
func refresh(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env, kind pluginapi.FactKind) error {
	s := snapshotOf(ws, env)
	if !s.usable() {
		return errors.New("paste the Bot User OAuth Token first")
	}
	if !s.wanted(kind) {
		return ctx.Err()
	}
	f := refreshing.start(ctx, s, kind)
	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// awaitFirst waits, as long as ctx allows, for the first read of kinds that
// were never read; a kind that is only old is asked for and not waited for.
// The reads carry the priority ctx is marked with (background if none).
func (s snapshot) awaitFirst(ctx context.Context, kinds ...pluginapi.FactKind) {
	if _, marked := ctx.Value(priorityKey{}).(priority); !marked {
		ctx = withPriority(ctx, prioBackground)
	}
	var waiting []*flight
	for _, kind := range kinds {
		if !s.wanted(kind) {
			continue
		}
		if s.unread(kind) {
			if f := refreshing.startIf(ctx, s, kind, func() bool { return s.unread(kind) }); f != nil {
				waiting = append(waiting, f)
			}
		} else if s.stale(kind) {
			refreshing.ask(ctx, s, kind)
		}
	}
	for _, f := range waiting {
		select {
		case <-f.done:
		case <-ctx.Done():
			return
		}
	}
}

// personOf turns a member choice into a person. The choice's Group carries
// the kind; an empty one is a person.
func personOf(c pluginapi.Choice) pluginapi.Person {
	p := pluginapi.Person{ID: c.ID, Label: c.Label, Title: c.Title, Kind: pluginapi.KindPerson}
	if c.Group == pluginapi.KindBot {
		p.Kind, p.Badge = pluginapi.KindBot, "APP"
	}
	return p
}

func emojiOf(c pluginapi.Choice) pluginapi.Emoji {
	return pluginapi.Emoji{Name: c.ID, Glyph: c.Glyph, Image: c.Image, Group: c.Group, Keywords: strings.Fields(c.Keywords)}
}
