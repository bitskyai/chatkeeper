package web

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Threads marked while their channel is still being read. Gate 8 keeps
// every approved thread found in a channel that capture has not read
// completely under the current rule yet, because nothing says when a
// reaction was made. That read can take minutes, and a thread somebody
// posts and marks meanwhile is exactly what the rule is for.
//
// Posted after the rule: proven by the platform's own order, no clock. Once
// an epoch exists, the host asks the plugin for the newest message of each
// channel it reads (pluginapi.ChannelOrder) and stores the answer with the
// epoch (delete_heads). The request is sent after the epoch began, so every
// thread that existed when the epoch began is in that channel no later than
// the stored message. A thread posted after it therefore did not exist when
// the epoch began; a message cannot carry a reaction older than itself, so
// every reaction on it was made under the current rule, and it is treated
// as in an armed channel. Only two message ids of one channel are ever
// compared: this computer's clock, the platform's clock and the difference
// between them play no part. A later reading only makes fewer threads new.
// Without a reading for the channel (not this platform, the request failed
// or was not made yet) no thread is new.
//
// Not proven either way: the thread is not deleted and not silently kept.
// When a live event showed it being marked while its channel was unread, or
// it was posted since the epoch began by this computer's clock, its delete
// waits for a person (statusConfirm): Keep or Delete now, on Activity. That
// evidence only chooses between asking and keeping; it deletes nothing.

// headRetry is the least time between two attempts to read the newest
// message of the same channel; headBudget bounds the attempts of one scan.
const (
	headRetry  = 30 * time.Second
	headBudget = 15 * time.Second
)

// markLimit bounds the remembered live marks.
const markLimit = 4096

// askReason is the delete step of a thread that waits for a person.
const askReason = "waiting for you: ChatKeeper cannot tell whether this thread was marked before or after delete was turned on"

// errUnproven calls a due delete off and asks a person instead.
var errUnproven = errors.New(askReason)

type markKey struct {
	ws string
	k  pluginapi.Key
}

// freshState is guarded by App.epochMu.
type freshState struct {
	// tried is when the newest message of a channel (the key's Channel)
	// was last asked for.
	tried map[markKey]time.Time
	// marks names the epoch in which a live event said a reaction of the
	// rule was added to a thread whose channel was not armed.
	marks map[markKey]string
}

func (a *App) channelOrder(wid string) (pluginapi.ChannelOrder, bool) {
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		return nil, false
	}
	order, ok := entry.Plugin.(pluginapi.ChannelOrder)
	return order, ok
}

// deleteChannels runs on the capture goroutine at the start of each scan,
// before any channel is read: the earlier a channel's newest message is
// known, the fewer threads have to wait for a person.
func (a *App) deleteChannels(ws pluginapi.Workspace, channels []string) {
	cur, ok := a.Manager.Entry(ws.ID)
	if !ok || epochSignature(ws) != epochSignature(cur.Workspace) {
		return
	}
	deadline := time.Now().Add(headBudget)
	for _, channel := range channels {
		if a.ctx.Err() != nil || time.Now().After(deadline) || !a.readHead(ws.ID, channel) {
			return
		}
	}
}

// readHead stores the newest message of channel with the current epoch of
// wid, if that epoch has none for it and the channel is not armed. It runs
// outside epochMu and gives up after a short timeout; a failed attempt is
// repeated no sooner than headRetry later. It returns false when the
// platform did not answer.
func (a *App) readHead(wid, channel string) bool {
	entry, ok := a.Manager.Entry(wid)
	if !ok {
		return true
	}
	order, ok := entry.Plugin.(pluginapi.ChannelOrder)
	if !ok {
		return true
	}
	var id string
	var all bool
	key := markKey{ws: wid, k: pluginapi.Key{Channel: channel}}
	a.epochMu.Lock()
	e := a.db.QueryRow("SELECT id, all_armed FROM delete_epochs WHERE workspace=?", wid).Scan(&id, &all)
	skip := e != nil || id == "" || all || time.Now().Before(a.fresh.tried[key].Add(headRetry))
	if !skip {
		var n int
		e = a.db.QueryRow(`SELECT (SELECT count(*) FROM delete_armed WHERE workspace=?1 AND channel=?2)
			+ (SELECT count(*) FROM delete_heads WHERE workspace=?1 AND channel=?2 AND epoch=?3)`, wid, channel, id).Scan(&n)
		skip = e != nil || n > 0
	}
	if !skip {
		if a.fresh.tried == nil {
			a.fresh.tried = map[markKey]time.Time{}
		}
		a.fresh.tried[key] = time.Now()
	}
	a.epochMu.Unlock()
	if skip {
		return true
	}
	// The epoch row exists: the request below is sent after it began.
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	newest, e := order.Newest(ctx, entry.Workspace, pluginapi.Env{Credentials: entry.Credentials, HTTP: a.opts.HTTP}, channel)
	cancel()
	if e != nil {
		slog.Info("newest message not read; threads marked while this channel is being checked wait for a person", "workspace", wid, "channel", channel, "error", errText(e))
		return false
	}
	var micro int64
	if !newest.IsZero() {
		micro = newest.UnixMicro()
	}
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	// Only for the epoch the request was sent under, and only once.
	if _, e = a.db.Exec(`INSERT INTO delete_heads(workspace,channel,epoch,newest)
		SELECT ?1,?2,?3,?4 WHERE EXISTS (SELECT 1 FROM delete_epochs WHERE workspace=?1 AND id=?3)
		ON CONFLICT(workspace,channel) DO UPDATE SET epoch=excluded.epoch, newest=excluded.newest WHERE delete_heads.epoch<>excluded.epoch`,
		wid, channel, id, micro); e != nil {
		slog.Warn("newest message not recorded", "workspace", wid, "error", errText(e))
	}
	return true
}

// newThread reports whether thread k of wid was provably posted after the
// current delete epoch began: it is later in its channel than the newest
// message read under that epoch, so every reaction on it was made under the
// current rule. It reads one row and takes no lock; it must not be called
// inside a transaction.
func (a *App) newThread(wid string, k pluginapi.Key) bool {
	order, ok := a.channelOrder(wid)
	if !ok {
		return false
	}
	var newest int64
	if e := a.db.QueryRow(`SELECT h.newest FROM delete_heads h JOIN delete_epochs e ON e.workspace=h.workspace AND e.id=h.epoch
		WHERE h.workspace=? AND h.channel=?`, wid, k.Channel).Scan(&newest); e != nil {
		return false
	}
	posted, ok := order.Posted(k)
	return ok && posted.UnixMicro() > newest
}

// deleteMarked remembers that a live event said a reaction of the rule was
// just added to thread k while its channel was not armed. It lets nothing
// be deleted: it only makes Gate 8 ask a person (askPerson).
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

// askPerson reports whether a thread Gate 8 would keep may well have been
// marked after the rule: a live event showed it being marked while its
// channel was not armed, or it was posted since the epoch began by this
// computer's clock. Then a person decides. It also returns the epoch.
func (a *App) askPerson(wid string, k pluginapi.Key) (epoch string, ask bool) {
	a.epochMu.Lock()
	defer a.epochMu.Unlock()
	var since int64
	if e := a.db.QueryRow("SELECT id, since FROM delete_epochs WHERE workspace=?", wid).Scan(&epoch, &since); e != nil || epoch == "" {
		return "", false
	}
	if a.fresh.marks[markKey{wid, k}] == epoch {
		return epoch, true
	}
	if order, ok := a.channelOrder(wid); ok {
		if posted, ok := order.Posted(k); ok && !posted.Before(time.Unix(since, 0)) {
			return epoch, true
		}
	}
	return epoch, false
}
