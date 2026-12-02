// Package core coordinates platform-neutral capture. Hints never authorize a save:
// root reactions are fetched again after each complete snapshot.
package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Health struct {
	State, ErrorClass string
	// LastError is the redacted cause of the most recent failure, if any.
	LastError         string
	LastCapture       time.Time
	Realtime          bool
	RealtimeConnected bool
	// RealtimeFailure is why the live connection cannot open, if the
	// session says; zero while it is open or only reconnecting.
	RealtimeFailure pluginapi.LiveFailure
}
type Runtime struct {
	OnCapture func(pluginapi.Key)
	OnArchive func(pluginapi.Key)
	// OnScanned runs on the capture goroutine after a channel was read
	// completely under view (history from the start, every candidate
	// stored with no gaps, no read failure); "" means the session cannot
	// read history at all. The scan reports the threads it saw carrying
	// the delete-approval reaction (see Scan).
	OnScanned func(channel, view string, scan Scan)
	// Unbaselined reports whether the host still records, for channel,
	// the reactions made before its delete rule (the channel is not armed
	// yet). Only then does a complete scan read reply reactions for
	// approvals when approvals anywhere in the thread count. Nil means
	// never.
	Unbaselined func(channel string) bool
	// OnChannels runs on the capture goroutine at the start of each scan,
	// with the channels it is about to read and before it reads any.
	OnChannels func(channels []string)
	// OnView runs on the capture goroutine when the runtime starts and
	// before each scan archives anything, with the reactions this session
	// can see: ViewRoots or ViewThreads.
	OnView                            func(view string)
	Workspace                         pluginapi.Workspace
	Plugin                            pluginapi.Plugin
	Env                               pluginapi.Env
	Store                             storage.Store
	Queue                             *Queue
	HookTimeout, StopTimeout, Backoff time.Duration
	mu                                sync.RWMutex
	health                            Health
	marked                            map[pluginapi.Key]bool
	active                            map[string]bool
	watermarks                        map[string]time.Time
	lastFull                          time.Time
	lastPoll                          time.Time
	setupPollUntil                    time.Time
	checks                            chan checkRequest
	archives                          chan archiveRequest
	// channelsRead is set once a check has filled active; like active it
	// belongs to the capture goroutine.
	channelsRead             bool
	activity                 []Activity
	realtimeUp, warnedNoLive bool
	// failures remembers the last reported cause per thread so a persistent
	// failure is logged and shown once per change, not on every poll.
	failures map[pluginapi.Key]string
	// gaps holds items the last capture of a thread could not store.
	gaps        map[pluginapi.Key][]pluginapi.Gap
	lastPollErr string
	// names caches channel display names reported by the plugin.
	names     map[string]string
	lastNames time.Time
	// wantNames are channel ids shown without a name, queued for refresh.
	wantNames   map[string]bool
	lastNameTry time.Time
	// polled is how many channels the last round read (see captureEvery).
	polled atomic.Int64
	// promptSweep is set when the next check of all channels is waited for
	// rather than routine (see pluginapi.WithRoutine).
	promptSweep atomic.Bool
	// catchUp is set by Resume when nothing was missed while capture was
	// stopped: until catchUpUntil, the checks of all channels that start
	// before capture's live connection is open, and the first after,
	// read only what is new and leave the saved threads to a later check.
	// It belongs to the capture goroutine.
	catchUp      bool
	catchUpUntil time.Time
	// inflight are the events taken from the queue and being handled, or
	// whose handling the runtime's stop cut short: Carry hands them on
	// (ack after handling). It belongs to the capture goroutine.
	inflight []pluginapi.Event
	// sweeping counts, per thread, the reads a check of all channels makes
	// of it off the capture goroutine; captured is when other work last
	// captured such a thread (captures counts them). See sweepRefresh.
	sweeping map[pluginapi.Key]int
	captured map[pluginapi.Key]uint64
	captures uint64
	// interrupted is set when the runtime stopped while its session was
	// down: events may have been missed meanwhile (see Carry).
	interrupted bool
}

func New(ws pluginapi.Workspace, p pluginapi.Plugin, env pluginapi.Env, store storage.Store) *Runtime {
	scoped := pluginapi.Credentials{}
	for k, v := range env.Credentials {
		scoped[k] = v
	}
	env.Credentials = scoped
	env.Log = pluginapi.RedactingLogger(env.Log, scoped)
	return &Runtime{Workspace: ws, Plugin: p, Env: env, Store: store, Queue: NewQueue(1024), HookTimeout: 30 * time.Second, StopTimeout: 10 * time.Second, Backoff: 5 * time.Second, marked: map[pluginapi.Key]bool{}, failures: map[pluginapi.Key]string{}, gaps: map[pluginapi.Key][]pluginapi.Gap{}, active: map[string]bool{}, names: map[string]string{}, watermarks: map[string]time.Time{}, sweeping: map[pluginapi.Key]int{}, captured: map[pluginapi.Key]uint64{}, checks: make(chan checkRequest), archives: make(chan archiveRequest)}
}
func (r *Runtime) Health() Health { r.mu.RLock(); defer r.mu.RUnlock(); return r.health }

// SetSetupPolling leases five-second checks while the test page sends heartbeats.
// A zero deadline ends the lease immediately; normal polling remains unchanged.
func (r *Runtime) SetSetupPolling(until time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setupPollUntil = until
}
func (r *Runtime) setupPolling() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return !r.setupPollUntil.IsZero() && time.Now().Before(r.setupPollUntil)
}

// NameTTL is how long cached channel names are trusted before a refresh, so a
// renamed channel shows its new name within the hour even without an event.
const NameTTL = time.Hour

// nameRetry throttles refreshes caused by an unknown or renamed channel.
const nameRetry = time.Minute

// ChannelName is the cached display name of a channel ("" when unknown). An
// unknown id is queued for the next background name refresh.
func (r *Runtime) ChannelName(id string) string {
	r.mu.RLock()
	n, known := r.names[id]
	queued := r.wantNames[id]
	r.mu.RUnlock()
	if (!known || n == "") && id != "" && !queued {
		r.mu.Lock()
		if r.wantNames == nil {
			r.wantNames = map[string]bool{}
		}
		r.wantNames[id] = true
		r.mu.Unlock()
	}
	return n
}

// renamed queues a channel whose name changed for the next refresh; the old
// name stays visible until then.
func (r *Runtime) renamed(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wantNames == nil {
		r.wantNames = map[string]bool{}
	}
	r.wantNames[id] = true
	r.lastNameTry = time.Time{}
}

func (r *Runtime) setNames(channels []pluginapi.Channel) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.names == nil {
		r.names = map[string]string{}
	}
	for _, ch := range channels {
		if ch.Name != "" {
			r.names[ch.ID] = ch.Name
		}
		delete(r.wantNames, ch.ID)
	}
	r.lastNames = r.now()
}

// label renders a channel for the technical activity log: "#name", or the id
// when the name is not known yet (which also queues a name refresh).
func (r *Runtime) label(id string) string {
	if n := r.ChannelName(id); n != "" {
		return "#" + n
	}
	return id
}

// refreshNames asks the plugin for channel names when the cache is older than
// NameTTL, or (at most once a minute) when a channel's name is unknown or was
// invalidated by a rename event.
func (r *Runtime) refreshNames(ctx context.Context, s pluginapi.Session, channels []string) {
	inspector, ok := s.(pluginapi.ChannelInspector)
	if !ok {
		return
	}
	now := r.now()
	r.mu.Lock()
	ids := slices.Clone(channels)
	missing := len(r.wantNames) > 0
	for id := range r.wantNames {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, id := range channels {
		if r.names[id] == "" {
			missing = true
		}
	}
	stale := r.lastNames.IsZero() || now.Sub(r.lastNames) >= NameTTL
	retry := r.lastNameTry.IsZero() || now.Sub(r.lastNameTry) >= nameRetry
	due := len(ids) > 0 && (stale || missing) && retry
	if due {
		r.lastNameTry = now
	}
	r.mu.Unlock()
	if !due {
		return
	}
	sort.Strings(ids)
	statuses, e := Call(ctx, r.HookTimeout, func(c context.Context) ([]pluginapi.ChannelStatus, error) {
		return inspector.InspectChannels(c, ids)
	})
	if e != nil {
		return
	}
	found := []pluginapi.Channel{}
	for _, st := range statuses {
		found = append(found, pluginapi.Channel{ID: st.ID, Name: st.Name})
	}
	r.setNames(found)
}

// Cause renders an error for users and logs: credential values of this
// workspace and credential-shaped text are removed and the length is bounded.
func (r *Runtime) Cause(e error) string {
	if e == nil {
		return ""
	}
	secrets := make([]string, 0, len(r.Env.Credentials))
	for _, v := range r.Env.Credentials {
		secrets = append(secrets, v)
	}
	// Remove this workspace's credentials from the untruncated plugin cause,
	// then truncate: truncating first could keep a credential's prefix.
	var pe *PluginError
	if errors.As(e, &pe) && pe.detail != "" {
		if msg := e.Error(); strings.HasSuffix(msg, pe.Error()) {
			return pluginapi.Redact(strings.TrimSuffix(msg, pe.Error())+ErrPlugin.Error()+": "+pe.detail, secrets...)
		}
	}
	return pluginapi.Redact(e.Error(), secrets...)
}
func (r *Runtime) logger() *slog.Logger {
	if r.Env.Log != nil {
		return r.Env.Log
	}
	return slog.Default()
}
func (r *Runtime) setLastError(cause string) {
	r.mu.Lock()
	r.health.LastError = cause
	r.mu.Unlock()
}

// noteResult logs and records a thread capture failure once per distinct cause,
// and records a successful capture that stored only part of the thread.
func (r *Runtime) noteResult(ctx context.Context, k pluginapi.Key, changed bool, e error) {
	result := "unchanged"
	if changed {
		result = "archived"
	}
	if e != nil {
		result = "failed"
	}
	r.logger().Info("thread archive result", "workspace", r.Workspace.ID, "channel", k.Channel, "root", k.RootTS, "result", result)

	if e != nil {
		if ctx.Err() != nil || errors.Is(e, context.Canceled) {
			return
		}
		cause := r.Cause(e)
		r.setLastError(cause)
		if r.failures[k] == cause {
			return
		}
		r.failures[k] = cause
		r.logger().Warn("thread archive failed", "workspace", r.Workspace.ID, "channel", k.Channel, "root", k.RootTS, "error", cause)
		r.record("error", "Archive failed for a thread in "+r.label(k.Channel)+" ("+k.RootTS+"): "+cause)
		return
	}
	if _, failed := r.failures[k]; failed {
		delete(r.failures, k)
		r.logger().Info("thread archive recovered", "workspace", r.Workspace.ID, "channel", k.Channel, "root", k.RootTS)
	}
	if gaps := r.gaps[k]; changed && len(gaps) > 0 {
		summary := GapSummary(gaps)
		r.logger().Warn("thread archived with missing items", "workspace", r.Workspace.ID, "channel", k.Channel, "root", k.RootTS, "missing", len(gaps), "detail", summary)
		r.record("archive", "Archived a thread in "+r.label(k.Channel)+" ("+k.RootTS+"); "+summary)
	}
}

// GapSummary describes missing archive items in one bounded line.
func GapSummary(gaps []pluginapi.Gap) string {
	if len(gaps) == 0 {
		return ""
	}
	parts := []string{}
	for i, g := range gaps {
		if i >= 3 {
			parts = append(parts, fmt.Sprintf("and %d more", len(gaps)-i))
			break
		}
		item := g.Kind
		if g.ID != "" {
			item += " " + g.ID
		}
		parts = append(parts, item+" ("+g.Reason+")")
	}
	noun := "item"
	if len(gaps) != 1 {
		noun = "items"
	}
	return pluginapi.Redact(fmt.Sprintf("%d %s not captured: %s", len(gaps), noun, strings.Join(parts, "; ")))
}
func (r *Runtime) state(state, class string) {
	r.mu.Lock()
	r.health.State = state
	r.health.ErrorClass = class
	r.mu.Unlock()
}
func class(e error) string {
	switch {
	case errors.Is(e, ErrPanic):
		return "panic"
	case errors.Is(e, ErrTimeout):
		return "timeout"
	default:
		return "capture"
	}
}
func (r *Runtime) now() time.Time {
	if r.Env.Now != nil {
		return r.Env.Now()
	}
	return time.Now()
}
func (r *Runtime) Refresh(ctx context.Context, s pluginapi.Session, k pluginapi.Key) (bool, error) {
	return r.refresh(ctx, s, k, "")
}
func (r *Runtime) refresh(ctx context.Context, s pluginapi.Session, k pluginapi.Key, item string) (bool, error) {
	changed, e := r.capture(ctx, s, k, item)
	r.noteResult(ctx, k, changed, e)
	return changed, e
}

// triggered applies the rule to the root and, for a realtime reaction on a
// reply (item), to that reply as re-read from the source. Polling passes no
// item, so it only ever matches reactions on the root.
func (r *Runtime) triggered(ctx context.Context, s pluginapi.Session, k pluginapi.Key, item string, root pluginapi.Root) (bool, error) {
	matched, e := Matches(r.Workspace.Trigger, root)
	if e != nil || matched || item == "" || item == k.RootTS {
		return matched, e
	}
	reader, ok := s.(pluginapi.ItemReader)
	if !ok {
		return false, nil
	}
	reply, e := Call(ctx, r.HookTimeout, func(c context.Context) (pluginapi.Root, error) { return reader.Item(c, k.Channel, k.RootTS, item) })
	if e != nil || reply.TS != item {
		return false, e
	}
	return Matches(r.Workspace.Trigger, pluginapi.Root{TS: k.RootTS, Reactions: reply.Reactions})
}
func (r *Runtime) capture(ctx context.Context, s pluginapi.Session, k pluginapi.Key, item string) (bool, error) {
	return r.captureWith(ctx, s, k, item, false)
}

// captureWith archives k; force replaces the reaction rule with an explicit
// request (a workflow step), every other check is unchanged.
func (r *Runtime) captureWith(ctx context.Context, s pluginapi.Session, k pluginapi.Key, item string, force bool) (changed bool, e error) {
	// A check of all channels reading k meanwhile must not apply what it
	// read, which this capture overtakes if it succeeds (sweepRefresh).
	defer func() { r.noteCaptured(k, e) }()
	read, e := r.readCapture(ctx, s, k, item, force)
	if e != nil {
		return false, e
	}
	return r.applyCapture(ctx, k, read)
}

// captureRead is what one capture of a thread read from the platform and
// the folder, before any of it is applied.
type captureRead struct {
	// off: the Save step is off; nothing is applied.
	off      bool
	previous *pluginapi.Snapshot
	// missing: the thread is gone from the platform.
	missing bool
	// unmatched: the rule does not match and nothing is saved yet.
	unmatched bool
	snapshot  pluginapi.Snapshot
}

// readCapture makes the reads of a capture of k. It touches no capture
// state, so a check of all channels can make it off the capture goroutine.
func (r *Runtime) readCapture(ctx context.Context, s pluginapi.Session, k pluginapi.Key, item string, force bool) (captureRead, error) {
	if r.Workspace.Workflow.SaveOff && !force {
		// The Save step is off: a reaction saves nothing, and a thread saved
		// earlier is left as it is.
		return captureRead{off: true}, nil
	}
	root, e := Call(ctx, r.HookTimeout, func(c context.Context) (pluginapi.Root, error) { return s.Root(c, k.Channel, k.RootTS) })
	if e != nil {
		return captureRead{}, e
	}
	previous, e := r.Store.Read(ctx, k)
	if e != nil {
		return captureRead{}, e
	}
	read := captureRead{previous: previous}
	if root.TS == "" {
		read.missing = true
		return read, nil
	}
	matched, e := r.triggered(ctx, s, k, item, root)
	if e != nil {
		return captureRead{}, e
	}
	matched = matched || force
	if !matched && previous == nil {
		read.unmatched = true
		return read, nil
	}
	snapshot, e := Call(ctx, r.HookTimeout, func(c context.Context) (pluginapi.Snapshot, error) { return s.Snapshot(c, k.Channel, root, previous) })
	if e != nil {
		return captureRead{}, e
	}
	e = Guard(ctx, r.HookTimeout, func(c context.Context) error { return r.Plugin.Content().Validate(c, snapshot) })
	if e != nil {
		return captureRead{}, e
	}
	root, e = Call(ctx, r.HookTimeout, func(c context.Context) (pluginapi.Root, error) { return s.Root(c, k.Channel, k.RootTS) })
	if e != nil {
		return captureRead{}, e
	}
	if root.TS == "" {
		read.missing = true
		return read, nil
	}
	matched, e = r.triggered(ctx, s, k, item, root)
	if e != nil {
		return captureRead{}, e
	}
	matched = matched || force
	if !matched && previous == nil {
		read.unmatched = true
		return read, nil
	}
	read.snapshot = snapshot
	return read, nil
}

// applyCapture saves what readCapture read and updates the capture state;
// on the capture goroutine only.
func (r *Runtime) applyCapture(ctx context.Context, k pluginapi.Key, read captureRead) (bool, error) {
	switch {
	case read.off:
		return false, nil
	case read.missing:
		return r.observeMissing(ctx, k, read.previous)
	case read.unmatched:
		delete(r.marked, k)
		return false, nil
	}
	snapshot := read.snapshot
	changed, e := r.Store.Save(ctx, k, snapshot)
	if e != nil {
		return false, e
	}
	r.marked[k] = true
	if len(snapshot.Manifest.Gaps) > 0 {
		r.gaps[k] = snapshot.Manifest.Gaps
	} else {
		delete(r.gaps, k)
	}
	if r.OnArchive != nil {
		r.OnArchive(k)
	}
	if changed {
		if r.OnCapture != nil {
			r.OnCapture(k)
		}
		r.mu.Lock()
		r.health.LastCapture = r.now()
		r.mu.Unlock()
		r.logger().Info("thread archived", "workspace", r.Workspace.ID, "channel", k.Channel, "root", k.RootTS, "missing_items", len(snapshot.Manifest.Gaps))
		r.record("archive", "Archived a thread in "+r.label(k.Channel)+" ("+k.RootTS+")")
	}
	return changed, nil
}

// Capture views: which reactions can archive a thread.
const (
	// ViewRoots: polling sees reactions on first messages only.
	ViewRoots = "roots"
	// ViewThreads: live events also archive on reactions to replies.
	ViewThreads = "threads"
)

func viewOf(caps pluginapi.Capabilities) string {
	if caps.Realtime {
		return ViewThreads
	}
	return ViewRoots
}

// Scan is what a complete channel scan saw besides what it archived.
type Scan struct {
	// Approved lists threads carrying the delete-approval reaction, from
	// anyone, on the root, or (when RepliesRead) on a reply. A thread
	// approved only that way is not archived by the scan (the trigger is
	// what archives), so the host baselines it here: adding the trigger
	// later must not delete it on the old approval.
	Approved []pluginapi.Key
	// RepliesRead is set when approvals on replies were read too.
	RepliesRead bool
}

func (r *Runtime) noteView(caps pluginapi.Capabilities) {
	if r.OnView != nil {
		r.OnView(viewOf(caps))
	}
}

func fatal(e error) bool { return errors.Is(e, ErrPanic) || errors.Is(e, ErrTimeout) }
func (r *Runtime) Backfill(ctx context.Context, s pluginapi.Session) (int, error) {
	return r.backfill(ctx, s, nil)
}

// A thread whose read fails during a check of all channels is read again
// later in the same check: after sweepPause, until sweepPatience has been
// waited in that channel, and unless it had failed in an earlier check. A plugin out of calls for
// the minute (after several workflow changes in a row, or told to slow
// down) refuses reads for a while; without the second try the check ended
// incomplete and the next came with the timer. Until a check is complete,
// newly marked threads count as marked before the change.
const (
	sweepPause    = 10 * time.Second
	sweepPatience = 80 * time.Second
)

// RecentWindow bounds incremental polls. A reaction can be added to a root of any
// age, and history reads filter by post time, so each poll rescans roots posted in
// this window; older roots are rescanned by the hourly full pass or Check now.
const RecentWindow = 24 * time.Hour

func (r *Runtime) backfill(ctx context.Context, s pluginapi.Session, trace *CheckReport) (int, error) {
	caps, e := Call(ctx, r.HookTimeout, func(context.Context) (pluginapi.Capabilities, error) { return s.Capabilities(), nil })
	if e != nil {
		return 0, e
	}
	r.noteView(caps)
	if !caps.ReadHistory {
		r.channelsRead = true
		// Nothing older can be read, so nothing older can match later.
		if r.OnScanned != nil {
			r.OnScanned("", viewOf(caps), Scan{})
		}
		return 0, nil
	}
	_, replyInspector := s.(pluginapi.ReplyInspector)
	if r.Workspace.AutoChannels {
		channels, e := Call(ctx, r.HookTimeout, s.Channels)
		if e != nil {
			return 0, e
		}
		r.active = map[string]bool{}
		for _, ch := range channels {
			r.active[ch.ID] = true
		}
		r.setNames(channels)
	} else {
		for _, ch := range r.Workspace.Channels {
			r.active[ch] = true
		}
	}
	r.channelsRead = true
	r.polled.Store(int64(len(r.active)))
	if r.OnChannels != nil {
		r.OnChannels(slices.Sorted(maps.Keys(r.active)))
	}
	keys, e := r.Store.Keys(ctx)
	if e != nil {
		return 0, e
	}
	now := r.now()
	repairKeys, repairGeneration := r.Queue.Repairs()
	full := trace != nil || repairGeneration > 0 || r.lastFull.IsZero() || now.Sub(r.lastFull) >= time.Hour
	// A check after a short stop that missed nothing (Resume) reads only
	// what was posted or marked since: the events of the stop were kept,
	// and the saved threads are read again by the next timed check. Read
	// all again, it took minutes after every delete (#148).
	catchUp := false
	if trace == nil && r.catchUp {
		catchUp = now.Before(r.catchUpUntil)
		// The live connection's own request for a check, made as it opens,
		// is covered as well: nothing was missed meanwhile.
		if h := r.Health(); !catchUp || h.RealtimeConnected || !h.Realtime {
			r.catchUp = false
		}
	}
	if catchUp {
		full = repairGeneration > 0
	}
	changed := 0
	var lastErr error
	channels := make([]string, 0, len(r.active))
	for channel := range r.active {
		channels = append(channels, channel)
	}
	sort.Strings(channels)
	if trace != nil {
		trace.Full = full
		r.inspectChannels(ctx, s, channels, trace)
	} else {
		r.refreshNames(ctx, s, channels)
	}
	scanned, fresh, unchanged := 0, 0, 0
	archived := map[pluginapi.Key]bool{}
	for _, k := range keys {
		archived[k] = true
	}
	for _, channel := range channels {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		if e := r.serveArchives(ctx, s, trace == nil); fatal(e) {
			return changed, e
		}
		var report *ChannelCheck
		chErr := false
		if trace != nil {
			report = trace.channel(channel)
		}
		oldest := ""
		if !full {
			water := r.watermarks[channel].Add(-5 * time.Minute)
			if recent := now.Add(-RecentWindow); recent.Before(water) {
				water = recent
			}
			if water.Unix() > 0 {
				oldest = fmt.Sprintf("%d.%06d", water.Unix(), water.Nanosecond()/1000)
			}
		}
		roots, e := callServing(ctx, r, s, trace == nil, func(c context.Context) ([]pluginapi.RootRef, error) {
			return Call(c, r.HookTimeout, func(c context.Context) ([]pluginapi.RootRef, error) { return s.History(c, channel, oldest) })
		})
		if fatal(e) {
			return changed, e
		}
		if e != nil {
			lastErr, chErr = e, true
			if report != nil {
				report.Error = r.Cause(e)
			}
		} else {
			r.watermarks[channel] = now
		}
		scanned += len(roots)
		if report != nil {
			report.Scanned = len(roots)
		}
		// waited is how long this channel's check has paused for refused
		// reads (sweepPatience).
		var waited time.Duration
		set := map[pluginapi.Key]bool{}
		approval := r.Workspace.CleanupApproval()
		approval.Who, approval.Match = "any", "any"
		scan := Scan{}
		approvedSeen := map[pluginapi.Key]bool{}
		noteApproved := func(k pluginapi.Key) {
			if !approvedSeen[k] {
				approvedSeen[k] = true
				scan.Approved = append(scan.Approved, k)
			}
		}
		for _, k := range roots {
			if err := ctx.Err(); err != nil {
				return changed, err
			}
			if k.Channel == channel {
				// History is only a candidate filter; Refresh re-reads authority.
				rule := r.Workspace.Trigger
				rule.Who = "any"
				matched, matchErr := Matches(rule, pluginapi.Root{TS: k.RootTS, Reactions: k.Reactions})
				if report != nil && len(k.Reactions) > 0 {
					report.addRoot(k, matched)
				}
				if matchErr != nil {
					lastErr, chErr = matchErr, true
					continue
				}
				if matched {
					set[pluginapi.Key{Channel: k.Channel, RootTS: k.RootTS}] = true
				}
				// Any approval counts here, whoever made it: a wider
				// baseline only keeps more.
				if ok, _ := Matches(approval, pluginapi.Root{TS: k.RootTS, Reactions: k.Reactions}); ok {
					noteApproved(pluginapi.Key{Channel: k.Channel, RootTS: k.RootTS})
				}
			}
		}
		// Approvals on replies, when they count, while the host still
		// baselines this channel: a complete scan only.
		replyApprovals := oldest == "" && len(approval.Reactions) > 0 && r.Workspace.ApprovalInThread() &&
			r.Unbaselined != nil && r.Unbaselined(channel)
		inspectReplies := full && caps.Realtime
		if replyApprovals {
			scan.RepliesRead = replyInspector
		}
		trigger := map[string]bool{}
		for _, n := range r.Workspace.Trigger.Reactions {
			trigger[n] = true
		}
		isApproval := map[string]bool{}
		for _, n := range approval.Reactions {
			isApproval[n] = true
		}

		// A full pass repairs events missed while live capture was disconnected,
		// including reply reactions. Re-read each candidate before authorizing save.
		// The same read finds approvals on replies for the baseline.
		if inspectReplies || replyApprovals {
			if inspector, ok := s.(pluginapi.ReplyInspector); ok {
				names := []string{}
				if inspectReplies {
					names = append(names, r.Workspace.Trigger.Reactions...)
				}
				if replyApprovals {
					names = append(names, approval.Reactions...)
				}
				for _, root := range roots {
					if root.Channel != channel || root.Replies <= 0 {
						continue
					}
					read := func() ([]pluginapi.ReplyReaction, error) {
						return callServing(ctx, r, s, trace == nil, func(c context.Context) ([]pluginapi.ReplyReaction, error) {
							return Call(c, r.HookTimeout, func(c context.Context) ([]pluginapi.ReplyReaction, error) {
								return inspector.ReplyReactions(c, []pluginapi.RootRef{root}, names)
							})
						})
					}
					replies, err := read()
					// A refused read is made again after a pause, like a
					// thread's below: the check must end complete.
					for err != nil && !fatal(err) && trace == nil && waited < sweepPatience && ctx.Err() == nil {
						waited += sweepPause
						if e := r.pauseServing(ctx, s, sweepPause); e != nil {
							return changed, e
						}
						replies, err = read()
					}
					if fatal(err) {
						return changed, err
					}
					if err != nil {
						lastErr, chErr = err, true
					}
					for _, reply := range replies {
						if reply.Channel != channel {
							continue
						}
						k := pluginapi.Key{Channel: channel, RootTS: reply.RootTS}
						if replyApprovals && isApproval[reply.Name] {
							noteApproved(k)
						}
						if !inspectReplies || !trigger[reply.Name] {
							continue
						}
						ok, err := r.sweepRefresh(ctx, s, k, reply.TS, trace == nil)
						if fatal(err) {
							return changed, err
						}
						if err != nil {
							lastErr, chErr = err, true
						} else if ok {
							changed++
						}
					}
				}
			}
		}
		if trace != nil {
			r.inspectReplies(ctx, s, roots, trace)
		}
		for k := range set {
			if !archived[k] {
				fresh++
			}
		}
		for _, k := range keys {
			if err := ctx.Err(); err != nil {
				return changed, err
			}
			if k.Channel == channel && !catchUp {
				set[k] = true
			}
		}
		// Overflow repair must re-read reply authority too: history only carries root reactions.
		for _, event := range repairKeys {
			if event.Channel != channel || event.ItemTS == "" {
				continue
			}
			k := pluginapi.Key{Channel: event.Channel, RootTS: event.RootTS}
			ok, err := r.sweepRefresh(ctx, s, k, event.ItemTS, trace == nil)
			if fatal(err) {
				return changed, err
			}
			if err != nil {
				lastErr, chErr = err, true
			} else if ok {
				changed++
			}
		}
		for _, event := range repairKeys {
			if event.Channel == channel && event.ItemTS == "" {
				set[pluginapi.Key{Channel: event.Channel, RootTS: event.RootTS}] = true
			}
		}
		pending := make([]pluginapi.Key, 0, len(set))
		for k := range set {
			pending = append(pending, k)
		}
		// A thread not saved yet comes first, the newest first: somebody
		// just marked it and waits, while the saved ones are only read
		// again. A paced plugin sends the later reads seconds apart, and in
		// no order the new thread could be the last of a dozen.
		slices.SortFunc(pending, func(a, b pluginapi.Key) int {
			if archived[a] != archived[b] {
				if archived[b] {
					return -1
				}
				return 1
			}
			// Timestamps of one platform have one form; this is an order
			// of reading only.
			if len(a.RootTS) != len(b.RootTS) {
				return len(b.RootTS) - len(a.RootTS)
			}
			return strings.Compare(b.RootTS, a.RootTS)
		})
		// A thread that already failed in an earlier check is not waited
		// for: its trouble is not a passing one.
		again, broken := map[pluginapi.Key]bool{}, map[pluginapi.Key]bool{}
		for k := range set {
			_, broken[k] = r.failures[k]
		}
		pause := false
		for len(pending) > 0 {
			k := pending[0]
			pending = pending[1:]
			if err := ctx.Err(); err != nil {
				return changed, err
			}
			if e := r.serveArchives(ctx, s, trace == nil); fatal(e) {
				return changed, e
			}
			if again[k] && pause {
				// Each round of further tries comes after one pause.
				pause = false
				waited += sweepPause
				if e := r.pauseServing(ctx, s, sweepPause); e != nil {
					return changed, e
				}
			}
			ok, e := r.sweepRefresh(ctx, s, k, "", trace == nil)
			if e != nil && !fatal(e) && trace == nil && !broken[k] && waited < sweepPatience && ctx.Err() == nil {
				// Again, after the other threads and a pause.
				again[k], pause = true, true
				pending = append(pending, k)
				continue
			}
			if report != nil {
				report.result(k.RootTS, ok, r.marked[k], r.Cause(e), r.gaps[k])
			}
			if fatal(e) {
				return changed, e
			}
			if e != nil {
				lastErr, chErr = e, true
				continue
			}
			if ok {
				changed++
			} else if r.marked[k] {
				unchanged++
			}
		}
		// The whole channel was read and every candidate stored whole: tell
		// the host, which uses it to tell reactions made before a rule from
		// new ones. A thread with gaps may hide an old reaction on a message
		// not read yet, so its channel stays unarmed until it is repaired.
		gapped := false
		for k, gaps := range r.gaps {
			if k.Channel == channel && len(gaps) > 0 {
				gapped = true
				break
			}
		}
		if !chErr && !gapped && oldest == "" && (full || !caps.Realtime || !replyInspector) && r.OnScanned != nil {
			r.OnScanned(channel, viewOf(caps), scan)
		}
	}
	if err := ctx.Err(); err != nil {
		return changed, err
	}
	r.mu.Lock()
	r.lastPoll = now
	r.mu.Unlock()
	summary := PollSummary(len(channels), scanned, fresh, changed, unchanged)
	if lastErr != nil {
		cause := r.Cause(lastErr)
		summary += "; some reads failed: " + cause
		r.setLastError(cause)
		if cause != r.lastPollErr {
			r.logger().Warn("poll had failures", "workspace", r.Workspace.ID, "error", cause)
		}
		r.lastPollErr = cause
	} else {
		r.lastPollErr = ""
		r.setLastError("")
	}
	r.record("poll", summary)
	if full && lastErr == nil {
		r.lastFull = now
	}
	if lastErr == nil {
		r.Queue.Repaired(repairGeneration)
	}
	return changed, lastErr
}

// PollSummary is the technical-log line for one poll, e.g. "Checked 1 channel ·
// 3 threads scanned · 0 new reactions · 0 archived · 3 unchanged". Unchanged
// threads were re-read and left as they were: nothing was written.
func PollSummary(channels, scanned, fresh, archived, unchanged int) string {
	s := Plural(channels, "channel", "channels") + " · " + Plural(scanned, "thread", "threads") + " scanned · " +
		Plural(fresh, "new reaction", "new reactions") + " · " + fmt.Sprintf("%d archived", archived)
	if unchanged > 0 {
		s += fmt.Sprintf(" · %d unchanged", unchanged)
	}
	return "Checked " + s
}

// Plural renders n with the singular or plural noun.
func Plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func (r *Runtime) Run(ctx context.Context) {
	delay := r.Backoff
	for ctx.Err() == nil {
		r.state("starting", "")
		e := r.runOnce(ctx)
		if r.Health().State == "quarantined" {
			// A stuck session's live connection is not to be trusted.
			r.interrupted = true
			return
		}
		if ctx.Err() != nil {
			if r.Health().State != "quarantined" {
				r.state("stopped", "")
			}
			return
		}
		if e != nil {
			cause := r.Cause(e)
			r.setLastError(cause)
			r.logger().Warn("workspace session failed", "workspace", r.Workspace.ID, "class", class(e), "error", cause)
			r.record("error", "Session failed ("+class(e)+"): "+cause)
		}
		if errors.Is(e, ErrTimeout) {
			r.state("quarantined", "timeout")
			r.interrupted = true
			return
		}
		r.state("failed", class(e))
		select {
		case <-ctx.Done():
			// Stopped between two sessions: no live connection was open.
			r.interrupted = true
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, 5*time.Minute)
	}
}

// realtimeWatch is how often a session's live connection state is read.
const realtimeWatch = 250 * time.Millisecond

func (r *Runtime) runOnce(ctx context.Context) error {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	s, e := Call(child, r.HookTimeout, func(c context.Context) (pluginapi.Session, error) { return r.Plugin.NewSession(c, r.Workspace, r.Env) })
	if e != nil {
		return e
	}
	var started <-chan struct{}
	defer func() {
		cancel()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), r.StopTimeout)
		defer stopCancel()
		if Guard(stopCtx, r.StopTimeout, s.Stop) != nil {
			r.state("quarantined", "stop")
		}
		if started != nil {
			select {
			case <-started:
			case <-stopCtx.Done():
				r.state("quarantined", "start")
			}
		}
	}()
	_, e = Call(child, r.HookTimeout, s.VerifyIdentity)
	if e != nil {
		return e
	}
	caps, e := Call(child, r.HookTimeout, func(context.Context) (pluginapi.Capabilities, error) { return s.Capabilities(), nil })
	if e != nil {
		return e
	}
	r.mu.Lock()
	r.health.Realtime = caps.Realtime
	// A new session opens its own connection: report it again.
	r.realtimeUp, r.health.RealtimeConnected, r.health.RealtimeFailure = false, false, pluginapi.LiveFailure{}
	warn := !caps.Realtime && r.Plugin.Manifest().Capabilities.Realtime && !r.warnedNoLive
	r.warnedNoLive = r.warnedNoLive || warn
	r.mu.Unlock()
	if warn {
		r.logger().Warn("no app token: workflow steps and instant capture are off", "workspace", r.Workspace.ID)
	}
	r.noteView(caps)
	r.state("running", "")
	realtime := make(chan error, 1)
	if caps.Realtime {
		startDone := make(chan struct{})
		started = startDone
		go func() {
			defer close(startDone)
			var startErr error
			defer func() {
				if v := recover(); v != nil {
					startErr = containPanic(v)
				}
				realtime <- startErr
			}()
			startErr = Contain(s.Start(child, r.enqueue))
		}()
	}
	// The connection's state is read on its own clock, not only between
	// two events: a check of all channels can take minutes when the
	// platform asks to wait, and the host closes its actions-only
	// connection, which drops every other event, only once this one is
	// reported open.
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		tick := time.NewTicker(realtimeWatch)
		defer tick.Stop()
		for {
			select {
			case <-child.Done():
				return
			case <-tick.C:
				r.observeRealtime(s)
			}
		}
	}()
	defer func() { cancel(); <-watched }()
	interval := r.Workspace.PollInterval
	if interval <= 0 {
		interval = 120 * time.Second
	}
	every := r.captureEvery(interval)
	ticker := time.NewTicker(every)
	setupTicker := time.NewTicker(5 * time.Second)
	defer setupTicker.Stop()
	defer ticker.Stop()
	// The first check of a session is waited for: it is what tells threads
	// marked before a workflow from those marked after it.
	r.promptSweep.Store(true)
	r.Queue.Push(pluginapi.Event{Kind: "backfill"})
	// One consumer owns mutable capture state. Timer enqueueing stays responsive to floods.
	go func() {
		for {
			select {
			case <-child.Done():
				return
			case <-setupTicker.C:
				if r.setupPolling() {
					r.Queue.Push(pluginapi.Event{Kind: "backfill"})
				}
			case <-ticker.C:
				r.Queue.Push(pluginapi.Event{Kind: "backfill"})
				if next := r.captureEvery(interval); next != every {
					every = next
					ticker.Reset(every)
				}
			}
		}
	}()
	for {
		select {
		case e := <-realtime:
			if e == nil {
				e = &PluginError{Cause: "live event connection ended"}
			}
			return e
		case req := <-r.checks:
			report, e := r.check(child, s, req)
			req.done <- report
			if fatal(e) {
				return e
			}
			continue
		case req := <-r.archives:
			e := r.archiveNow(child, s, req)
			if fatal(e) {
				return e
			}
			continue
		default:
		}
		r.observeRealtime(s)
		popCtx, popCancel := context.WithTimeout(child, 100*time.Millisecond)
		event, e := r.Queue.Pop(popCtx)
		popCancel()
		if e != nil {
			if child.Err() != nil {
				return child.Err()
			}
			continue
		}
		if event.Kind == "backfill" {
			// A check started by the timer, or by the plugin after a lost
			// connection, is routine: the plugin may pace it. The first of
			// a session and a repair are not.
			// Either kind reads every marked thread again and leaves the
			// plugin's reserve to the work about one thread.
			_, e = r.Backfill(pluginapi.WithSweep(pluginapi.WithRoutine(child, !r.promptSweep.Swap(false)), true), s)
		} else {
			_, e = r.handle(child, s, event)
		}
		if fatal(e) {
			return e
		}
		if e != nil {
			r.state("running", class(e))
		} else {
			r.state("running", "")
		}
	}
}

type Supervisor struct{ Runtimes []*Runtime }

func (s Supervisor) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, r := range s.Runtimes {
		wg.Add(1)
		go func() { defer wg.Done(); r.Run(ctx) }()
	}
	wg.Wait()
}

// Deliver hands the runtime an event received for it elsewhere, such as on
// the connection that stood in for its own while it was stopped. It may be
// called before Run and from any goroutine.
func (r *Runtime) Deliver(e pluginapi.Event) bool { return r.enqueue(e) }

func (r *Runtime) enqueue(e pluginapi.Event) bool {
	if e.Kind == pluginapi.EventChannel {
		// A rename never archives anything: the next check (at most one poll
		// interval away) reads the new name.
		if e.Channel != "" {
			r.renamed(e.Channel)
		}
		return true
	}
	ok := r.Queue.Push(e)
	if !ok {
		r.promptSweep.Store(true)
		r.logger().Warn("capture queue overflow; full repair scheduled")
	}
	return ok
}

func (r *Runtime) observeMissing(ctx context.Context, k pluginapi.Key, previous *pluginapi.Snapshot) (bool, error) {
	if previous == nil {
		return false, nil
	}
	r.marked[k] = true
	missing := pluginapi.Snapshot{Manifest: previous.Manifest, Messages: []pluginapi.Message{}, Users: map[string]pluginapi.Message{}, Blobs: map[string]pluginapi.Blob{}}
	missing.Manifest.Schema = 2
	missing.Manifest.MessageCount = 0
	missing.Manifest.Files = []pluginapi.Attachment{}
	changed, e := r.Store.Save(ctx, k, missing)
	if e == nil && r.OnArchive != nil {
		r.OnArchive(k)
	}
	return changed, e
}
