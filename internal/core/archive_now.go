package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// ErrNotCaptured reports a thread outside the workspace's captured channels.
var ErrNotCaptured = errors.New("ChatKeeper does not capture this channel: add it in Settings and invite the app")

// ErrSourceMissing reports a thread the source no longer returns.
var ErrSourceMissing = errors.New("the message was not found; it may have been deleted or the app cannot read it")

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
		return nil, fmt.Errorf("capture is not running (state: %s); try again shortly", h.State)
	}
	req := archiveRequest{ctx: ctx, key: k, done: make(chan archiveResult, 1)}
	select {
	case r.archives <- req:
	case <-ctx.Done():
		return nil, errors.New("capture did not respond; try again shortly")
	}
	select {
	case res := <-req.done:
		return res.snapshot, res.err
	case <-ctx.Done():
		return nil, errors.New("archiving did not finish in time; it continues in the background")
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
		req.done <- archiveResult{err: errors.New(r.Cause(e))}
		return e
	}
	snap, e := r.Store.Read(ctx, k)
	if e == nil && (snap == nil || len(snap.Messages) == 0) {
		e = ErrSourceMissing
	}
	req.done <- archiveResult{snapshot: snap, err: e}
	return nil
}
