package web

import (
	"context"
	"log/slog"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Threads posted after the rule. Gate 8 keeps every approved thread found
// in a channel that capture has not read completely under the current rule
// yet, because nothing says when a reaction was made. That read can take
// minutes, and a thread somebody posts and marks meanwhile is exactly what
// the rule is for. One thing does say enough: a message cannot carry a
// reaction older than itself, so a thread whose first message was posted
// after the epoch began has only reactions made under the current rule,
// and is treated as in an armed channel.
//
// "After the epoch began" is decided on the platform's clock alone, never
// by comparing it with this computer's: once an epoch exists, the host asks
// the plugin for the platform's time (pluginapi.Clock) and stores the answer
// with the epoch (delete_epochs.platform_since). The request is sent after
// the epoch began, so the answer is not earlier than the platform's time at
// that moment; a later answer only makes fewer threads count as new. The
// local clock is used as well, in the safe direction only: the stored time
// is the later of the two. A thread is new when its first message was
// posted more than newThreadMargin after the stored time; the margin covers
// the platform's own servers disagreeing with each other.
//
// Without a reading (no clock on this platform, the request failed, or it
// has not been made yet) no thread is new and Gate 8 is what it was.

// newThreadMargin is how much later than the epoch's clock reading a
// thread's first message must have been posted.
const newThreadMargin = 5 * time.Second

// clockRetry is the least time between two attempts to read the platform's
// clock for the same workspace.
const clockRetry = 30 * time.Second

// markLimit bounds the remembered live marks.
const markLimit = 4096

type markKey struct {
	ws string
	k  pluginapi.Key
}

// freshState is guarded by App.epochMu.
type freshState struct {
	// tried is when the platform's clock was last asked for, per workspace.
	tried map[string]time.Time
	// marks names the epoch in which a live event said a reaction of the
	// rule was added to a thread whose channel was not armed.
	marks map[markKey]string
}

func (a *App) platformClock(wid string) (pluginapi.Clock, bool) {
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		return nil, false
	}
	clock, ok := entry.Plugin.(pluginapi.Clock)
	return clock, ok
}

// readEpochClock stores a reading of the platform's clock with the current
// epoch of wid if it has none and a channel may still be unarmed. It runs
// on the capture goroutine, outside epochMu, and gives up after a short
// timeout; a failed attempt is repeated no sooner than clockRetry later.
func (a *App) readEpochClock(wid string) {
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		return
	}
	clock, ok := entry.Plugin.(pluginapi.Clock)
	if !ok {
		return
	}
	var id string
	var all bool
	var mark int64
	a.epochMu.Lock()
	e := a.db.QueryRow("SELECT id, all_armed, platform_since FROM delete_epochs WHERE workspace=?", wid).Scan(&id, &all, &mark)
	tried := time.Now()
	skip := e != nil || id == "" || all || mark != 0 || tried.Before(a.fresh.tried[wid].Add(clockRetry))
	if !skip {
		if a.fresh.tried == nil {
			a.fresh.tried = map[string]time.Time{}
		}
		a.fresh.tried[wid] = tried
	}
	a.epochMu.Unlock()
	if skip {
		return
	}
	// The epoch row exists: the request below is sent after it began.
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	at, e := clock.PlatformNow(ctx, entry.Workspace, pluginapi.Env{Credentials: entry.Credentials, HTTP: a.opts.HTTP})
	cancel()
	if e != nil || at.IsZero() {
		slog.Info("platform clock not read; threads marked while a channel is being checked stay kept", "workspace", wid, "error", errText(e))
		return
	}
	if local := a.builtin.now(); local.After(at) {
		at = local
	}
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	if _, e = a.db.Exec("UPDATE delete_epochs SET platform_since=? WHERE workspace=? AND id=? AND platform_since=0", dueUnix(at), wid, id); e != nil {
		slog.Warn("platform clock not recorded", "workspace", wid, "error", errText(e))
		return
	}
	delete(a.fresh.tried, wid)
}

// postedAfterRule reports whether thread k of wid was provably posted after
// the current delete epoch began: every reaction on it was then made under
// the current rule. It reads one row and takes no lock; it must not be
// called inside a transaction.
func (a *App) postedAfterRule(wid string, k pluginapi.Key) bool {
	clock, ok := a.platformClock(wid)
	if !ok {
		return false
	}
	var mark int64
	if e := a.db.QueryRow("SELECT platform_since FROM delete_epochs WHERE workspace=?", wid).Scan(&mark); e != nil || mark <= 0 {
		return false
	}
	posted, ok := clock.Posted(k)
	return ok && posted.After(time.Unix(mark, 0).Add(newThreadMargin))
}

// deleteMarked remembers that a live event said a reaction of the rule was
// just added to thread k while its channel was not armed. It only words why
// the thread is kept (keptReason); it lets nothing be deleted.
func (a *App) deleteMarked(ws pluginapi.Workspace, k pluginapi.Key, _ string) {
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	var id string
	var all bool
	if e := a.db.QueryRow("SELECT id, all_armed FROM delete_epochs WHERE workspace=?", ws.ID).Scan(&id, &all); e != nil || id == "" || all {
		return
	}
	if armed, e := a.armedLocked(ws.ID, k.Channel); e != nil || armed {
		return
	}
	if len(a.fresh.marks) >= markLimit {
		a.fresh.marks = nil
	}
	if a.fresh.marks == nil {
		a.fresh.marks = map[markKey]string{}
	}
	a.fresh.marks[markKey{ws.ID, k}] = id
}

// keptReason says why Gate 8 keeps thread k. A thread seen being marked by
// a live event while its channel was not armed, or one posted since the
// epoch began (by this computer's clock: this only chooses the words), was
// not marked before the rule; ChatKeeper just could not prove it.
func (a *App) keptReason(wid string, k pluginapi.Key) string {
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	var id string
	var since int64
	if e := a.db.QueryRow("SELECT id, since FROM delete_epochs WHERE workspace=?", wid).Scan(&id, &since); e != nil || id == "" {
		return keptBefore
	}
	if a.fresh.marks[markKey{wid, k}] == id {
		return keptChecking
	}
	if clock, ok := a.platformClock(wid); ok {
		if posted, ok := clock.Posted(k); ok && !posted.Before(time.Unix(since, 0)) {
			return keptChecking
		}
	}
	return keptBefore
}
