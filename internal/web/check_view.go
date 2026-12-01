package web

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// checkView is a Check now result prepared for a person: plain words, emoji
// as glyphs, readable thread labels and relative times (design §2). The
// capture loop's own words, raw errors and ids are kept in Tech, which only
// Activity's technical log shows.
type checkView struct {
	Workspace         string
	Running           bool
	Started, Finished when
	Took              string
	// Rule is what marks a thread to save, as glyphs: "🗄️ or 📥".
	Rule string
	// Error is a real problem, in words. A platform that only asked
	// ChatKeeper to wait is not one: that is Slow.
	Error string
	// Slow is the calm slow-down line; nil when nothing was slowed down.
	Slow       *slowView
	Connection string
	Channels   []channelCheckView
	Findings   []findingView
	// Tech is the report as the capture loop wrote it, one line each.
	Tech []string
}

type channelCheckView struct {
	Label, Title   string
	Summary, Error string
	// Note says, calmly, that the channel was not looked at yet.
	Note    string
	Omitted int
	Roots   []rootCheckView
}

type rootCheckView struct {
	Label, Title, URL, Reactions, Result string
}

type findingView struct {
	Kind, Title, Text string
	// Tip is a tooltip with the ids the finding is about.
	Tip string
}

var findingTitles = map[string]string{
	"problem": "Needs attention",
	"tip":     "Why a thread was not saved",
}

// slowedDown reports whether a cause from the capture loop is the platform
// asking ChatKeeper to wait, which is not a failure: nothing is lost.
func slowedDown(cause string) bool {
	return strings.Contains(strings.ToLower(cause), "rate limit")
}

// plainCause says a raw cause in words, without the platform's codes. The
// raw text stays in the technical log.
func plainCause(raw, platform string) string {
	low := strings.ToLower(raw)
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(low, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("no space left", "read-only file system", "permission denied"):
		return "ChatKeeper could not write to your folder"
	case has("deadline exceeded", "timeout", "timed out"):
		return "it took too long"
	case has("no such host", "connection refused", "connection reset", "dial tcp", "network is unreachable", "unexpected eof"):
		return "ChatKeeper could not reach " + platform
	case has("not_in_channel", "not in channel", "not a member"):
		return "ChatKeeper is not in this channel"
	case has("scope", "not_allowed", "not allowed", "restricted", "permission"):
		return platform + " did not allow it"
	case has("auth", "token", "account_inactive"):
		return platform + " no longer accepts ChatKeeper's connection"
	case has("not_found", "not found"):
		return "the thread is no longer there"
	}
	return "something went wrong; ChatKeeper will try again"
}

// checkError says why a check ended without (all of) its results.
func checkError(raw, platform string) string {
	rest, reads := strings.CutPrefix(raw, "Some reads failed: ")
	switch {
	case raw == "":
		return ""
	case reads:
		return "ChatKeeper could not look at everything: " + plainCause(rest, platform) + "."
	case strings.Contains(raw, "paused while"):
		return "ChatKeeper is paused while another task finishes. Check again in a moment."
	case strings.HasPrefix(raw, "This workspace is not running"):
		return "ChatKeeper is not connected right now. Home shows what to fix."
	case strings.HasPrefix(raw, "Capture is not running"):
		return "ChatKeeper is not checking right now. It tries again on its own; check again shortly."
	case strings.HasPrefix(raw, "Capture did not respond"):
		return "ChatKeeper was busy and did not answer. It tries again on its own; check again shortly."
	case strings.HasPrefix(raw, "The check is still running"):
		return "The check is taking a long time. What it finds shows up in Activity."
	}
	return "Something went wrong. ChatKeeper will try again."
}

var reactionCount = regexp.MustCompile(`^:(.+): ×(\d+)$`)

// reactionGlyphs turns the report's ":name: ×2" into "🗄️ ×2"; one
// reaction is the glyph alone.
func reactionGlyphs(raw []string, glyph func(string) string) string {
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		m := reactionCount.FindStringSubmatch(r)
		if m == nil {
			continue
		}
		g := glyph(m[1])
		if m[2] != "1" {
			g += " ×" + m[2]
		}
		out = append(out, g)
	}
	return strings.Join(out, " ")
}

// ruleGlyphs is the marks that save a thread: "🗄️", "🗄️ or 📥", or
// "🗄️ and 📥" when all are needed.
func ruleGlyphs(t pluginapi.Trigger, glyph func(string) string) string {
	out := make([]string, len(t.Reactions))
	for i, n := range t.Reactions {
		out[i] = glyph(n)
	}
	if core.MatchAny(t) {
		return strings.Join(out, " or ")
	}
	return strings.Join(out, " and ")
}

// rootResult says what happened to one thread. saved tells whether a copy
// is already kept; it is asked only when the report does not say.
func rootResult(raw, platform string, saved func() (bool, error)) (text string, kept bool) {
	cause, failed := strings.CutPrefix(raw, "archive failed: ")
	switch {
	case failed && !slowedDown(cause):
		return "Could not save: " + plainCause(cause, platform), false
	case failed, raw == "matched":
		// Slowed down, or the check ended before this thread's turn.
		isSaved, err := saved()
		if err != nil {
			return "Couldn't read what's saved", false
		}
		if isSaved {
			return "Already saved", true
		}
		if failed {
			return "Will be saved when ChatKeeper continues", false
		}
		return "Will be saved on the next check", false
	case raw == "archived":
		return "Saved", true
	case strings.HasPrefix(raw, "archived; "):
		if n, e := strconv.Atoi(strings.SplitN(strings.TrimPrefix(raw, "archived; "), " ", 2)[0]); e == nil {
			return "Saved, but " + core.Plural(n, "part", "parts") + " could not be saved", true
		}
		return "Saved, but some parts could not be saved", true
	case strings.HasPrefix(raw, "already archived"):
		return "Already saved", true
	case strings.HasPrefix(raw, "not archived"):
		return "Not saved: the mark was gone when ChatKeeper looked again", false
	case raw == "not matched":
		return "Not marked", false
	}
	return "", false
}

// checkWords is what a report is put into words with: the platform's name,
// its stored facts and how threads and channels are called here.
type checkWords struct {
	// platform is the platform's name; empty when it is not known.
	platform string
	facts    pluginapi.WorkspaceFacts
	// saved tells whether a copy of the thread is kept.
	saved func(pluginapi.Key) (bool, error)
	// channel and thread are the labels; url is the saved copy's page.
	channel func(id string) string
	thread  func(pluginapi.Key) string
	url     func(pluginapi.Key) string
}

// newCheckView prepares a report; running may be nil (setup wizard).
func (a *App) newCheckView(ctx context.Context, running *app.Running, r *core.CheckReport, pending bool, started time.Time) *checkView {
	w := checkWords{
		saved:   func(pluginapi.Key) (bool, error) { return false, nil },
		channel: func(id string) string { return channelLabel(running, id) },
		thread: func(k pluginapi.Key) string {
			if t := postedAt(k.RootTS); !t.IsZero() {
				return "thread from " + t.Local().Format("2 Jan 2006 15:04")
			}
			return "a thread"
		},
	}
	if running != nil {
		w.platform = running.Entry.Plugin.Manifest().Name
		if reader := factReaderOf(running.Entry); reader != nil {
			// What is stored, never a call to the platform.
			w.facts = a.factsNow(ctx, factSource{ws: running.Entry.Workspace, env: a.factEnv(running.Entry), reader: reader})
		}
		// The saved copies are listed once, and only when a thread's
		// result does not say whether it has one.
		var kept map[pluginapi.Key]bool
		var readErr error
		w.saved = func(k pluginapi.Key) (bool, error) {
			if kept == nil {
				kept = map[pluginapi.Key]bool{}
				if running.Store != nil {
					keys, err := running.Store.Keys(ctx)
					readErr = err
					if err != nil {
						slog.Warn("could not read saved threads", "workspace", running.Entry.Workspace.ID, "error", err)
					}
					for _, key := range keys {
						kept[key] = true
					}
				}
			}
			return kept[k], readErr
		}
		w.thread = func(k pluginapi.Key) string { return a.threadLabel(ctx, running, k) }
		w.url = func(k pluginapi.Key) string { return viewURL(running.Entry.Workspace.ID, k) }
	}
	return checkViewOf(r, w, pending, started, time.Now())
}

// checkViewOf puts a report into words.
func checkViewOf(r *core.CheckReport, w checkWords, pending bool, started, now time.Time) *checkView {
	v := &checkView{Running: pending, Started: at(started, now)}
	if r == nil {
		return v
	}
	v.Workspace = r.Workspace
	if !r.Started.IsZero() {
		v.Started = at(r.Started, now)
	}
	if !r.Finished.IsZero() {
		v.Finished = at(r.Finished, now)
		v.Took = "under a second"
		if secs := int(r.Finished.Sub(r.Started).Round(time.Second) / time.Second); secs > 0 {
			v.Took = core.Plural(secs, "second", "seconds")
		}
	}
	platform := w.platform
	if platform == "" {
		platform = "the chat app"
	}
	choices := directoryOf(w.facts).reactions
	glyph := func(name string) string { return emojiGlyph(name, choices) }
	tech := func(format string, args ...any) { v.Tech = append(v.Tech, fmt.Sprintf(format, args...)) }

	slow := slowedDown(r.Error)
	if !slow {
		v.Error = checkError(r.Error, platform)
	}
	if r.Error != "" {
		tech("error: %s", r.Error)
	}
	v.Rule = ruleGlyphs(r.Trigger, glyph)
	every := core.Every(r.Interval)
	switch {
	case !r.Realtime:
		v.Connection = "Checks every " + every
	case r.RealtimeConnected:
		v.Connection = "Connected · instant"
	default:
		v.Connection = "The instant connection is down · checks every " + every
	}
	match := "any"
	if !core.MatchAny(r.Trigger) {
		match = "all"
	}
	tech("trigger %s (%s) · full scan %t · live events %t, connected %t %s · backup check every %s", colonList(r.Trigger.Reactions), match, r.Full, r.Realtime, r.RealtimeConnected, r.RealtimeDetail, every)

	finding := func(kind, tip, format string, args ...any) {
		v.Findings = append(v.Findings, findingView{Kind: kind, Title: findingTitles[kind], Text: fmt.Sprintf(format, args...), Tip: tip})
	}
	needed := map[string]bool{}
	for _, n := range r.Trigger.Reactions {
		needed[n] = true
	}
	if len(r.Channels) == 0 && !r.Finished.IsZero() {
		finding("problem", "", "ChatKeeper is not watching any channel yet. Invite it to a channel, then check again.")
	}
	anyMarked, matchedRoot := false, map[pluginapi.Key]bool{}
	names := map[string]string{}
	for _, ch := range r.Channels {
		cv := channelCheckView{Title: channelTitle(ch.ID), Omitted: ch.Omitted}
		if ch.Name != "" {
			cv.Label = "#" + ch.Name
		} else {
			cv.Label = w.channel(ch.ID)
		}
		names[ch.ID] = cv.Label
		tech("channel %s %s · member known %t, member %t · %d scanned · %d omitted%s%s", ch.ID, cv.Label, ch.MemberKnown, ch.Member, ch.Scanned, ch.Omitted, labelled(" · problem: ", ch.Problem), labelled(" · error: ", ch.Error))
		var parts []string
		switch {
		case !ch.MemberKnown:
		case ch.Member:
			parts = append(parts, "ChatKeeper is in this channel")
		default:
			parts = append(parts, "ChatKeeper is not in this channel yet")
			finding("problem", cv.Title, "ChatKeeper is not in %s. Invite it to the channel, then check again.", cv.Label)
		}
		if ch.Problem != "" {
			finding("problem", cv.Title, "%s needs a look: %s.", cv.Label, plainCause(ch.Problem, platform))
		}
		switch {
		case ch.Error == "":
		case slowedDown(ch.Error):
			slow = true
			cv.Note = "Not looked at yet. ChatKeeper looks when it continues."
		default:
			cv.Error = "Could not look at this channel: " + plainCause(ch.Error, platform) + "."
		}
		marked := 0
		for _, root := range ch.Roots {
			k := pluginapi.Key{Channel: ch.ID, RootTS: root.RootTS}
			tech("thread %s/%s · %s · matched %t · %s", ch.ID, root.RootTS, strings.Join(root.Reactions, " "), root.Matched, root.Result)
			rv := rootCheckView{Title: threadTitle(k), Reactions: reactionGlyphs(root.Reactions, glyph)}
			cause, failed := strings.CutPrefix(root.Result, "archive failed: ")
			slow = slow || failed && slowedDown(cause)
			var has bool
			rv.Result, has = rootResult(root.Result, platform, func() (bool, error) { return w.saved(k) })
			if root.Matched || failed || has {
				marked++
			}
			some := false
			for _, raw := range root.Reactions {
				if m := reactionCount.FindStringSubmatch(raw); m != nil && needed[m[1]] {
					some = true
				}
			}
			anyMarked = anyMarked || some
			matchedRoot[k] = root.Matched
			rv.Label = w.thread(k)
			if has && w.url != nil {
				rv.URL = w.url(k)
			}
			if some && !root.Matched && !has && !failed {
				rv.Result = "Not marked yet: it needs " + v.Rule
				finding("tip", rv.Title, "A thread in %s has some of the marks, but it needs %s.", cv.Label, v.Rule)
			}
			cv.Roots = append(cv.Roots, rv)
		}
		// A channel that could not be looked at has no counts to give.
		if ch.Error == "" || ch.Scanned > 0 || len(ch.Roots) > 0 {
			parts = append(parts, core.Plural(ch.Scanned, "thread", "threads")+" looked at")
			if reacted := len(ch.Roots) + ch.Omitted; reacted != marked {
				parts = append(parts, strconv.Itoa(reacted)+" with a reaction")
			}
			if ch.Omitted == 0 || marked > 0 {
				parts = append(parts, strconv.Itoa(marked)+" marked")
			}
		}
		cv.Summary = strings.Join(parts, " · ")
		v.Channels = append(v.Channels, cv)
	}
	for _, reply := range r.Replies {
		k := pluginapi.Key{Channel: reply.Channel, RootTS: reply.RootTS}
		if matchedRoot[k] {
			continue
		}
		anyMarked = true
		in := names[reply.Channel]
		if in == "" {
			in = "a channel"
		}
		if r.Realtime {
			finding("tip", threadTitle(k), "%s is on a reply in %s. ChatKeeper saves such a thread as soon as the mark is added while it is connected.", glyph(reply.Name), in)
		} else {
			finding("tip", threadTitle(k), "%s is on a reply in %s. ChatKeeper sees a mark on the first message of a thread only: add it there.", glyph(reply.Name), in)
		}
	}
	if !anyMarked && v.Rule != "" && len(r.Channels) > 0 && !r.Finished.IsZero() && !slow && v.Error == "" {
		finding("tip", "", "No marked thread found. Add %s to the first message of a thread to save it.", v.Rule)
	}
	for _, f := range r.Findings {
		tech("finding (%s) %s%s%s", f.Kind, f.Text, labelled(" · channel ", f.Channel), labelled(" · thread ", f.RootTS))
	}
	if len(r.Findings) == 0 {
		for _, h := range r.Hints {
			tech("finding %s", h)
		}
	}
	if slow {
		// The same line as Home (design §1.2). Without the platform's word
		// on when it continues, the line promises no time.
		v.Slow = &slowView{Platform: w.platform}
		if s := slowdown(pluginapi.WorkspaceFacts{Rate: pluginapi.RateState{Until: w.facts.Rate.Until}, Capabilities: w.facts.Capabilities}, w.platform, hostNow()); s != nil {
			v.Slow = s
		}
	}
	return v
}

// labelled is label+text, or nothing for no text.
func labelled(label, text string) string {
	if text == "" {
		return ""
	}
	return label + text
}
