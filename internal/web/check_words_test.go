//go:build !noslack && !windows

package web

import (
	"bytes"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi/pluginapitest"
)

// slowCause is what the capture loop reports for a read the platform asked
// it to wait for.
const slowCause = "plugin failure: API rate limited; waiting for Retry-After before the next read"

// checkJargon is what the Check now result may not say outside the
// technical log (design §2), besides the words and shapes in banned.
var checkJargon = regexp.MustCompile(`(?i)plugin|API rate limited|Retry-After|rate.limit|archive|\breads?\b|live events|backup check|polling|scanned|capture|socket mode|manifest|epoch|\(any\)|\(all\)|:[a-z0-9_+-]+:`)

// checkPanelOf renders the Check now panel as the page does.
func checkPanelOf(t *testing.T, v *checkView) (raw, text string) {
	t.Helper()
	var b bytes.Buffer
	if e := adminPages.ExecuteTemplate(&b, "checkpanel", v); e != nil {
		t.Fatal(e)
	}
	return b.String(), words(b.String())
}

// words is the visible copy with its white space folded.
func words(page string) string { return strings.Join(strings.Fields(shown(page)), " ") }

// wordsOf puts a report into words as a workspace with the fixture's emoji
// does, without a running workspace.
func wordsOf(r *core.CheckReport) *checkView {
	w := checkWords{
		facts:   pluginapitest.Fixture(pluginapi.PlanFree),
		saved:   func(pluginapi.Key) (bool, error) { return false, nil },
		channel: func(string) string { return "a channel" },
		thread:  func(pluginapi.Key) string { return "a thread" },
	}
	return checkViewOf(r, w, false, time.Time{}, time.Now())
}

// plainCheck fails when the panel shows jargon, an id or a raw time.
func plainCheck(t *testing.T, text string) {
	t.Helper()
	if m := checkJargon.FindString(text); m != "" {
		t.Fatalf("Check now shows %q: %s", m, text)
	}
	if m := banned.FindString(text); m != "" {
		t.Fatalf("Check now shows the banned %q: %s", m, text)
	}
}

func slowReport(roots ...core.RootCheck) *core.CheckReport {
	now := time.Now()
	return &core.CheckReport{
		Workspace: "fixture", Started: now.Add(-2 * time.Second), Finished: now, Full: true,
		Realtime: true, RealtimeConnected: true, Interval: 2 * time.Minute,
		Trigger:  pluginapi.Trigger{Reactions: []string{"file_cabinet"}, Match: "any"},
		Error:    "Some reads failed: " + slowCause,
		Channels: []core.ChannelCheck{{ID: "CFIXTURE", Name: "fixture-channel", MemberKnown: true, Member: true, Scanned: 11, Roots: roots}},
	}
}

// A check the platform slowed down is one calm line, never an alert: the
// threads already saved say so, the others say they will be saved, and the
// raw cause stays in the technical log.
func TestCheckNowSlowedDownIsOneCalmLine(t *testing.T) {
	f := newBuiltinFixture(t, `{mode: builtin, delete: {enabled: false}}`)
	send := f.session()
	f.react("white_check_mark", "UOWNER", true)
	f.waitArchived()
	facts := pluginapitest.Fixture(pluginapi.PlanFree)
	facts.Rate = pluginapi.RateState{Until: time.Now().Add(40 * time.Second), Method: "conversations.replies"}
	useFakeFacts(t, f, pluginapitest.NewFakeFacts(facts))
	failed := "archive failed: " + slowCause
	report := slowReport(
		core.RootCheck{RootTS: builtinRoot, Reactions: []string{":file_cabinet: ×1", ":inbox_tray: ×1"}, Matched: true, Result: failed},
		core.RootCheck{RootTS: "1000000100.000001", Reactions: []string{":file_cabinet: ×2"}, Matched: true, Result: failed},
	)
	f.a.reportMu.Lock()
	f.a.checks["fixture"] = &checkState{started: report.Started, report: report}
	f.a.reportMu.Unlock()

	for _, path := range []string{"/activity", "/settings/check?workspace=fixture"} {
		page := send("GET", path, nil).Body.String()
		plain, tech, _ := strings.Cut(page, `id="technical-log"`)
		i := strings.Index(plain, `class="check-log"`)
		if i < 0 {
			t.Fatalf("%s: no Check now panel: %s", path, plain)
		}
		panel := plain[i:]
		if j := strings.Index(panel, `class="feed"`); j >= 0 {
			panel = panel[:j]
		}
		text := words(panel)
		if !regexp.MustCompile(`⏸ Slack asked ChatKeeper to slow down\. It will continue at \d+:\d\d [AP]M \(in \d+ seconds\)\. Nothing is lost; marked threads are saved as soon as it resumes\.`).MatchString(text) {
			t.Fatalf("%s: no calm slow-down line: %s", path, text)
		}
		for _, gone := range []string{"plugin", "API rate limited", "Retry-After", "archive failed", ":file_cabinet:", ":inbox_tray:", "failed", "Could not"} {
			if strings.Contains(text, gone) {
				t.Fatalf("%s: slowed-down check shows %q: %s", path, gone, text)
			}
		}
		plainCheck(t, strings.ReplaceAll(text, "Slack asked", "asked"))
		if strings.Contains(panel, `role="alert"`) || strings.Contains(panel, "notice error") {
			t.Fatalf("%s: a slow-down is shown as an error: %s", path, panel)
		}
		for _, want := range []string{"Connected · instant", "ChatKeeper is in this channel", "11 threads looked at · 2 marked", "🗄️", "📥", "Already saved", "Will be saved when ChatKeeper continues"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s: missing %q: %s", path, want, text)
			}
		}
		if strings.Count(text, "Already saved") != 1 || strings.Count(text, "Will be saved when ChatKeeper continues") != 1 {
			t.Fatalf("%s: wrong results per thread: %s", path, text)
		}
		// The technical log keeps the raw cause and the ids.
		if path == "/activity" {
			for _, want := range []string{"Last Check now", slowCause, "CFIXTURE", builtinRoot, ":file_cabinet:"} {
				if !strings.Contains(words(tech), want) {
					t.Fatalf("technical log lost %q: %s", want, words(tech))
				}
			}
		}
	}
}

// Without the platform's own word on when it continues, the line is still
// calm and promises nothing it does not know.
func TestCheckNowSlowedDownWithoutATime(t *testing.T) {
	report := slowReport(core.RootCheck{RootTS: "1000000100.000001", Reactions: []string{":file_cabinet: ×1"}, Matched: true, Result: "archive failed: " + slowCause})
	report.Channels[0].Error = slowCause
	// A channel the check never got to has nothing to count.
	report.Channels = append(report.Channels, core.ChannelCheck{ID: "CFIXTURE2", Name: "fixture-other", MemberKnown: true, Member: true, Error: slowCause})
	raw, text := checkPanelOf(t, wordsOf(report))
	if !strings.Contains(text, "#fixture-other · ChatKeeper is in this channel Not looked at yet. ChatKeeper looks when it continues.") || strings.Contains(text, "No reactions") {
		t.Fatal(text)
	}
	if !strings.Contains(text, "asked to slow down during this check. Nothing is lost; marked threads are saved as soon as it resumes.") {
		t.Fatal(text)
	}
	if strings.Contains(raw, `role="alert"`) || strings.Contains(text, "It will continue at") {
		t.Fatal(raw)
	}
	plainCheck(t, text)
}

// A check that worked reads in plain words, with emoji as glyphs.
func TestCheckNowResultInPlainWords(t *testing.T) {
	now := time.Now()
	report := &core.CheckReport{
		Workspace: "fixture", Started: now.Add(-2 * time.Second), Finished: now, Full: true, Interval: 2 * time.Minute,
		Trigger: pluginapi.Trigger{Reactions: []string{"file_cabinet"}, Match: "any"},
		Channels: []core.ChannelCheck{
			{ID: "CFIXTURE", Name: "fixture-channel", MemberKnown: true, Member: true, Scanned: 11, Roots: []core.RootCheck{
				{RootTS: "1000000100.000001", Reactions: []string{":file_cabinet: ×1"}, Matched: true, Result: "archived"},
				{RootTS: "1000000200.000001", Reactions: []string{":file_cabinet: ×3"}, Matched: true, Result: "already archived (unchanged)"},
				{RootTS: "1000000300.000001", Reactions: []string{":file_cabinet: ×1"}, Matched: true, Result: "archived; 2 items not captured: file F0FIXTURE1 (too large); file F0FIXTURE2 (too large)"},
				{RootTS: "1000000400.000001", Reactions: []string{":eyes: ×1"}, Result: "not matched"},
			}},
			{ID: "CFIXTURE2", Name: "fixture-other", MemberKnown: true, Scanned: 0},
		},
	}
	v := wordsOf(report)
	raw, text := checkPanelOf(t, v)
	plainCheck(t, text)
	for _, want := range []string{
		"Check now results", "took 2 seconds · saves threads marked 🗄️", "Checks every 2 minutes",
		"ChatKeeper is in this channel · 11 threads looked at · 4 with a reaction · 3 marked",
		"🗄️ ×3", "Saved", "Already saved", "Saved, but 2 parts could not be saved", "Not marked",
		"ChatKeeper is not in this channel yet",
		"ChatKeeper is not in #fixture-other. Invite it to the channel, then check again.",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q: %s", want, text)
		}
	}
	if strings.Contains(raw, "notice error") || strings.Contains(text, "slow down") {
		t.Fatal("a check that worked shows an error or a slow-down", raw)
	}
	// Raw results and ids are kept for the technical log.
	tech := strings.Join(v.Tech, "\n")
	for _, want := range []string{"CFIXTURE", "1000000300.000001", "F0FIXTURE1", "already archived (unchanged)", ":file_cabinet:"} {
		if !strings.Contains(tech, want) {
			t.Fatalf("technical lines lost %q: %s", want, tech)
		}
	}
}

// A real failure is still a problem, with its cause in words; the raw
// error is kept for the technical log.
func TestCheckNowRealFailureHasAPlainCause(t *testing.T) {
	now := time.Now()
	cause := "plugin failure: Post \"https://api.example/conversations.replies\": dial tcp: lookup api.example: no such host"
	report := &core.CheckReport{
		Workspace: "fixture", Started: now.Add(-time.Second), Finished: now, Realtime: true, Interval: 2 * time.Minute,
		Trigger: pluginapi.Trigger{Reactions: []string{"file_cabinet", "inbox_tray"}, Match: "all"},
		Error:   "Some reads failed: " + cause,
		Channels: []core.ChannelCheck{{ID: "CFIXTURE", Name: "fixture-channel", MemberKnown: true, Member: true, Scanned: 3, Error: "plugin failure: history: missing_scope (needed: channels:history)", Roots: []core.RootCheck{
			{RootTS: "1000000100.000001", Reactions: []string{":file_cabinet: ×1", ":inbox_tray: ×1"}, Matched: true, Result: "archive failed: " + cause},
		}}},
	}
	v := wordsOf(report)
	raw, text := checkPanelOf(t, v)
	plainCheck(t, text)
	for _, want := range []string{
		"ChatKeeper could not look at everything: ChatKeeper could not reach the chat app",
		"Could not save: ChatKeeper could not reach the chat app",
		"Could not look at this channel: the chat app did not allow it",
		"saves threads marked 🗄️ and 📥",
		"The instant connection is down · checks every 2 minutes",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q: %s", want, text)
		}
	}
	if !strings.Contains(raw, `role="alert"`) || strings.Contains(text, "slow down") {
		t.Fatal("a real failure is not shown as a problem", raw)
	}
	if tech := strings.Join(v.Tech, "\n"); !strings.Contains(tech, "no such host") || !strings.Contains(tech, "missing_scope") {
		t.Fatal("technical lines lost the raw error", tech)
	}
}

// Every way a check can end without results is said in words.
func TestCheckNowErrorsInWords(t *testing.T) {
	for raw, want := range map[string]string{
		"Capture is paused while cleanup runs":                      "ChatKeeper is paused while another task finishes. Check again in a moment.",
		"This workspace is not running. Check Settings for errors.": "ChatKeeper is not connected right now. Home shows what to fix.",
		"Capture is not running (state: backoff, last error: auth: invalid_auth). It retries automatically; check again shortly or see Settings.": "ChatKeeper is not checking right now. It tries again on its own; check again shortly.",
		"Capture did not respond (state: running). It retries automatically; check again shortly.":                                                "ChatKeeper was busy and did not answer. It tries again on its own; check again shortly.",
		"The check is still running; results will appear in recent activity.":                                                                     "The check is taking a long time. What it finds shows up in Activity.",
	} {
		v := wordsOf(&core.CheckReport{Workspace: "fixture", Error: raw, Hints: []string{raw}})
		_, text := checkPanelOf(t, v)
		if !strings.Contains(text, want) {
			t.Errorf("%q reads %q", raw, text)
		}
		plainCheck(t, text)
		if !strings.Contains(strings.Join(v.Tech, "\n"), raw) {
			t.Errorf("technical lines lost %q", raw)
		}
	}
}

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// An unreadable catalog must not be mistaken for an empty one.
func TestCheckNowUnreadableSavedState(t *testing.T) {
	f := newBuiltinFixture(t, `{mode: builtin, delete: {enabled: false}}`)
	running := *f.a.Manager.List()[0]
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	running.Store = store
	var logs lockedLog
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	report := slowReport(core.RootCheck{RootTS: builtinRoot, Matched: true, Result: "matched"}, core.RootCheck{RootTS: "1000000100.000001", Matched: true, Result: "archive failed: " + slowCause})
	v := f.a.newCheckView(t.Context(), &running, report, false, time.Time{})
	_, text := checkPanelOf(t, v)
	if strings.Count(strings.ToLower(text), "couldn't read what's saved") != 2 {
		t.Fatalf("missing unknown saved state: %s", text)
	}
	if strings.Contains(text, "Will be saved") || strings.Contains(text, "Already saved") {
		t.Fatalf("claimed a saved state: %s", text)
	}
	if !strings.Contains(logs.String(), "error=") {
		t.Fatalf("missing store error log: %s", logs.String())
	}
}
