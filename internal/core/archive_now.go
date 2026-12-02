package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"time"
)

// ErrNotCaptured reports a thread outside the workspace's captured channels.
var ErrNotCaptured = errors.New("ChatKeeper does not capture this channel: add it in Settings and invite the app")

// ErrSourceMissing reports a thread the source no longer returns.
var ErrSourceMissing = errors.New("the message was not found; it may have been deleted or the app cannot read it")

// Reasons a thread cannot be archived on request, so callers can word each.
var (
	ErrCaptureNotRunning = errors.New("capture is not running")
	ErrCaptureNoResponse = errors.New("capture did not respond; try again shortly")
	ErrArchiveTimeout    = errors.New("archiving did not finish in time; it continues in the background")
	// ErrCaptureFailed wraps a capture that ran and failed; its text is the
	// source's own (already redacted) cause and is for logs only.
	ErrCaptureFailed = errors.New("capture failed")
)

type captureFailure struct{ cause string }

func (e captureFailure) Error() string        { return e.cause }
func (e captureFailure) Is(target error) bool { return target == ErrCaptureFailed }

type archiveRequest struct {
	ctx  context.Context
	key  pluginapi.Key
	done chan archiveResult
}
type archiveResult struct {
	snapshot *pluginapi.Snapshot
	err      error
}

// ArchiveNow captures one thread on request, without requiring the reaction
// rule: the request itself (a workflow step) is the trigger. Channel
// boundaries, content validation and storage verification still apply. It
// returns the stored snapshot.
func (r *Runtime) ArchiveNow(ctx context.Context, k pluginapi.Key) (*pluginapi.Snapshot, error) {
	if h := r.Health(); r.archives == nil || h.State != "running" {
		return nil, fmt.Errorf("%w (state: %s); try again shortly", ErrCaptureNotRunning, h.State)
	}
	req := archiveRequest{ctx: ctx, key: k, done: make(chan archiveResult, 1)}
	select {
	case r.archives <- req:
	case <-ctx.Done():
		return nil, ErrCaptureNoResponse
	}
	select {
	case res := <-req.done:
		return res.snapshot, res.err
	case <-ctx.Done():
		return nil, ErrArchiveTimeout
	}
}

func (r *Runtime) archiveNow(ctx context.Context, s pluginapi.Session, req archiveRequest) error {
	k := req.key
	if !r.active[k.Channel] {
		req.done <- archiveResult{err: ErrNotCaptured}
		return nil
	}
	if req.ctx.Err() != nil {
		req.done <- archiveResult{err: req.ctx.Err()}
		return nil
	}
	changed, e := r.captureWith(ctx, s, k, "", true)
	r.noteResult(ctx, k, changed, e)
	if e != nil {
		req.done <- archiveResult{err: captureFailure{cause: r.Cause(e)}}
		return e
	}
	snap, e := r.Store.Read(ctx, k)
	if e == nil && (snap == nil || len(snap.Messages) == 0) {
		e = ErrSourceMissing
	}
	req.done <- archiveResult{snapshot: snap, err: e}
	return nil
}

// serveArchives does, while a check of all channels is under way and between
// two of its threads, the work about one thread that somebody waits for: the
// captures asked for with ArchiveNow (a deletion that is due waits for one)
// and the events that arrived, such as a new reaction. Without this they
// waited for the whole check, which a busy workspace or a paced plugin makes
// long. Background scans also yield to pending user checks. None of this
// work is routine or uses the background sweep allowance.
func (r *Runtime) serveArchives(ctx context.Context, s pluginapi.Session, serveChecks bool) error {
	// Only background scans yield to user scans; a user scan cannot nest
	// another user scan. All capture state stays on this consumer.
	if serveChecks {
		select {
		case req := <-r.checks:
			report, e := r.check(pluginapi.WithSweep(pluginapi.WithRoutine(ctx, false), false), s, req)
			req.done <- report
			if fatal(e) {
				return e
			}
		default:
		}
	}
	asked := pluginapi.WithSweep(pluginapi.WithRoutine(ctx, false), false)
	for {
		select {
		case req := <-r.archives:
			if e := r.archiveNow(asked, s, req); fatal(e) {
				return e
			}
			continue
		default:
		}
		break
	}
	// Bounded, so a flood of events cannot keep the check from ending.
	for range 32 {
		event, ok := r.Queue.PopThread()
		if !ok {
			break
		}
		key := pluginapi.Key{Channel: event.Channel, RootTS: event.RootTS}
		if !r.active[key.Channel] || event.Kind != "reaction" && !r.marked[key] {
			continue
		}
		if _, e := r.refresh(asked, s, key, event.ItemTS); fatal(e) {
			return e
		}
	}
	return nil
}

// pauseServing waits d inside a check, still serving the captures asked for
// with ArchiveNow and pending user checks. It returns early with the
// context's error or a fatal one.
func (r *Runtime) pauseServing(ctx context.Context, s pluginapi.Session, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		if e := r.serveArchives(ctx, s, true); fatal(e) {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case <-tick.C:
		}
	}
}
