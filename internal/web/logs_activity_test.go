//go:build !noslack && !windows

package web

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/internal/logging"
)

// feedOf is Activity's visible copy above the technical log.
func feedOf(page string) string {
	if i := strings.Index(page, `id="technical-log"`); i >= 0 {
		page = page[:i]
	}
	return shown(page)
}

// A full run reads as at most six plain lines, in words, under a day, and
// no id or step state shows outside the technical log (design §2.5, §4.4).
func TestActivityFullRunInWords(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, notify: {enabled: true, reaction: inbox_tray}, delete: {enabled: true, undo_minutes: 0}}`)
	send := f.session()
	f.react("wastebasket", "UOWNER", true)
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("delete done", stepIs(stepDelete, statusDone))
	raw := send("GET", "/activity", nil).Body.String()
	feed := feedOf(raw)
	for _, want := range []string{"Activity", "Today", "Saved ", "Wrote ", "Marked it saved in Slack", "Checked the saved copy, then deleted", "Deleted ✓", "Problems only", "Last 7 days", "Check now", "Download for support", "Technical log"} {
		if !strings.Contains(shown(raw), want) {
			t.Fatalf("Activity lacks %q: %s", want, feed)
		}
	}
	lines := regexp.MustCompile(`(?s)<ol class="run-lines">(.*?)</ol>`).FindStringSubmatch(raw)
	if lines == nil {
		t.Fatal("no run lines", raw)
	}
	if n := strings.Count(lines[1], "<li>"); n < 3 || n > 6 {
		t.Fatalf("a full run reads as %d lines", n)
	}
	if m := banned.FindString(offNav(feed)); m != "" {
		t.Fatalf("feed shows %q: %s", m, feed)
	}
	for _, tech := range []string{"done", "skipped", "save_file", "CFIXTURE", builtinRoot} {
		if regexp.MustCompile(`\b` + regexp.QuoteMeta(tech) + `\b`).MatchString(feed) {
			t.Fatalf("feed shows the technical %q", tech)
		}
	}
	// The technical log still has the ids and states.
	if !strings.Contains(raw, "Recent runs") || !strings.Contains(raw, "Delete · done") {
		t.Fatal("technical log lost the run table")
	}
	if strings.Contains(feed, "Needs you") {
		t.Fatal("a run that worked needs nobody", feed)
	}
	// No file path, including its thread id, may hide in a tooltip.
	beforeTech := strings.Split(raw, `id="technical-log"`)[0]
	if strings.Contains(beforeTech, `title="`+f.home) || strings.Contains(beforeTech, builtinRoot+`.md`) {
		t.Fatal("file tooltip leaks thread id")
	}
	// Filters: problems only and a search that matches nothing say so.
	for _, path := range []string{"/activity?show=problems", "/activity?q=no-such-thread"} {
		if got := feedOf(send("GET", path, nil).Body.String()); !strings.Contains(got, "Nothing matches these filters.") || strings.Contains(got, "Wrote ") {
			t.Fatalf("%s: %s", path, got)
		}
	}
	if got := feedOf(send("GET", "/activity?when=today&q=slack", nil).Body.String()); !strings.Contains(got, "Wrote ") {
		t.Fatal("search by a line's words found nothing", got)
	}
	// The log refreshes itself from a fragment, not the whole page.
	frag := send("GET", "/activity?lines=1", nil).Body.String()
	if !strings.HasPrefix(frag, `<pre id="log-lines"`) || strings.Contains(frag, "<html") {
		t.Fatal("log refresh is not a fragment", frag)
	}
}

// Every problem has its cause in words and one fix, listed under Needs
// you and kept open in the feed; Problems only shows just those.
func TestActivityProblemsHaveFixes(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, delete: {enabled: true, undo_minutes: 0}}`)
	send := f.session()
	f.react("wastebasket", "UOWNER", true)
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("delete done", stepIs(stepDelete, statusDone))
	set := func(s stepState) {
		f.a.builtin.mu.Lock()
		defer f.a.builtin.mu.Unlock()
		r, _ := f.a.loadRun("fixture", builtinKey)
		r.Steps[stepDelete] = &s
		if e := f.a.saveRun("fixture", builtinKey, r, time.Now()); e != nil {
			t.Fatal(e)
		}
	}
	set(stepState{Status: statusSkipped, Error: "kept: 1 of 4 messages (from 1 person) can't be deleted", At: time.Now().Unix()})
	raw := send("GET", "/activity", nil).Body.String()
	feed := feedOf(raw)
	for _, want := range []string{"Needs you (1)", "Kept in Slack: it has messages from other people, and Slack only lets admins delete those.", "Ask an admin"} {
		if !strings.Contains(feed, want) {
			t.Fatalf("Activity lacks %q: %s", want, feed)
		}
	}
	if !strings.Contains(raw, `data-copy="ask-admin-fixture-`) || !strings.Contains(raw, `<details class="run problem-run" open>`) {
		t.Fatal("the problem has no copy button, or its run is closed", raw)
	}
	set(stepState{Status: statusFailed, Final: true, Error: "cant_delete_message", At: time.Now().Unix()})
	raw = send("GET", "/activity?show=problems", nil).Body.String()
	feed = feedOf(raw)
	if !strings.Contains(feed, "Slack refused to delete it. Your saved copy is safe.") || !strings.Contains(raw, `name="action" value="retry">Try again</button>`) || strings.Contains(feed, "cant_delete_message") {
		t.Fatal("refused delete lacks its words or its fix", feed)
	}
	for _, state := range []string{statusHeld, statusWaiting} {
		set(stepState{Status: state, Error: "waiting for a cleanup owner's delete-approval reaction", At: time.Now().Unix()})
		raw = send("GET", "/activity?show=problems", nil).Body.String()
		if !strings.Contains(feedOf(raw), "Needs you (1)") || !strings.Contains(raw, `value="keep">Keep`) || state == statusHeld && !strings.Contains(raw, `value="delete_now">Delete now`) {
			t.Fatalf("%s lacks decision in Problems", state)
		}
	}

	set(stepState{Status: statusWaiting, Error: "waiting for the earlier steps to succeed", At: time.Now().Unix()})
	if got := feedOf(send("GET", "/activity?show=problems", nil).Body.String()); strings.Contains(got, "Needs you") {
		t.Fatal("ordinary step wait asks for delete approval")
	}

	// A kept thread the person chose to keep is news, not a problem.
	set(stepState{Status: statusSkipped, Error: keptOne, At: time.Now().Unix()})
	feed = feedOf(send("GET", "/activity", nil).Body.String())
	if strings.Contains(feed, "Needs you") || !strings.Contains(feed, "Kept in Slack: you chose to keep it") {
		t.Fatal("a thread kept on purpose shows as a problem", feed)
	}
}

func TestActivitySystemEventsInWords(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		ev      core.Activity
		want    string
		problem bool
	}{
		{core.Activity{At: now, Kind: "realtime", Text: "Live events connected"}, "Connected · instant", false},
		{core.Activity{At: now, Kind: "check", Text: "Check now finished: 2 channels, 0 findings"}, "Check now finished: 2 channels, 0 findings", false},
		{core.Activity{At: now, Kind: "error", Text: "Archive failed for a thread in #general (1700000000.000100): boom"}, "Couldn't save a thread in #general. ChatKeeper will try again.", true},
		{core.Activity{At: now, Kind: "error", Text: "Session failed (auth): invalid_auth"}, "ChatKeeper lost its connection to Slack. It will try again.", true},
	} {
		row, ok := systemEvent("Slack", c.ev, now)
		if !ok || row.Text != c.want || row.Problem != c.problem || row.Problem && !row.Check {
			t.Errorf("%+v became %+v", c.ev, row)
		}
	}
	for _, kind := range []string{"archive", "poll"} {
		if _, ok := systemEvent("Slack", core.Activity{At: now, Kind: kind, Text: "x"}, now); ok {
			t.Errorf("%s is shown in the feed", kind)
		}
	}
}

// An error needs someone only until ChatKeeper has worked again.
func TestActivityErrorClearsAfterRecovery(t *testing.T) {
	now := time.Now()
	failed := core.Activity{At: now.Add(-time.Minute), Kind: "error", Text: "Archive failed for a thread in #general (1700000000.000100): boom"}
	rows := systemRows("Slack", []core.Activity{failed}, now)
	if len(rows) != 1 || !rows[0].Problem {
		t.Fatal("a fresh error needs nobody", rows)
	}
	rows = systemRows("Slack", []core.Activity{{At: now, Kind: "archive", Text: "Archived a thread"}, failed}, now)
	if len(rows) != 1 || rows[0].Problem || rows[0].Check || rows[0].Text == "" {
		t.Fatal("an error ChatKeeper recovered from still needs someone", rows)
	}
}

func TestActivityDownloadRedactsTokens(t *testing.T) {
	home := t.TempDir()
	sink, e := logging.Open(home, 100000, 2, &bytes.Buffer{}, slog.LevelInfo)
	if e != nil {
		t.Fatal(e)
	}
	defer sink.Close()
	bot, user, app := "xox"+"b-synthetic-0000", "xox"+"p-synthetic-1111", "xapp"+"-synthetic-2222"
	sink.Logger.Error("refused", "credential", bot, "detail", "Bearer "+user, "app", app)
	// Simulate a writer bypassing the logger, including JSON unicode escapes.
	file, e := os.OpenFile(filepath.Join(home, "logs", "chatkeeper.log"), os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	_, e = file.WriteString(`{"msg":"refused Bearer synthetic-bearer", "token":"xapp-\u0073ynthetic-escaped", "bot":"xox\u0062-synthetic-escaped-bot", "bearer":"Bearer\u0020synthetic-escaped-bearer"}` + "\n")
	if e != nil {
		t.Fatal(e)
	}
	file.Close()
	a := &App{opts: Options{Home: home}}
	for _, path := range []string{"/activity", "/activity?download=1"} {
		w := httptest.NewRecorder()
		a.logsPage(w, httptest.NewRequest("GET", path, nil), "csrf")
		for _, secret := range []string{"synthetic-0000", "synthetic-1111", "synthetic-2222", "synthetic-bearer", "ynthetic-escaped"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Errorf("%s leaks %s", path, secret)
			}
		}
		if !strings.Contains(w.Body.String(), "refused") {
			t.Fatal("lost safe log text")
		}
	}
}

func TestActivityRedactsThreadTitle(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}}`)
	f.mu.Lock()
	f.text = "Bearer synthetic-title xox" + "b-synthetic-title xapp" + "-synthetic-title"
	f.mu.Unlock()
	send := f.session()
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("file done", stepIs(stepSave, statusDone))

	f.a.builtin.mu.Lock()
	run, _ := f.a.loadRun("fixture", builtinKey)
	run.Steps[stepDelete] = &stepState{Status: statusFailed, Final: true, Error: "cant_delete_message", At: time.Now().Unix()}
	if err := f.a.saveRun("fixture", builtinKey, run, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.a.builtin.mu.Unlock()
	raw := send("GET", "/activity", nil).Body.String()
	if strings.Contains(raw, "synthetic-title") {
		t.Fatal("Activity leaks thread title credentials")
	}
}

func TestDayLabel(t *testing.T) {
	now := time.Date(2026, 11, 30, 15, 0, 0, 0, time.Local)
	for in, want := range map[time.Time]string{
		now.Add(-time.Hour):          "Today",
		now.AddDate(0, 0, -1):        "Yesterday",
		now.AddDate(0, 0, -3):        "Friday 27 November",
		now.AddDate(-1, 0, 0):        "Sunday 30 November 2025",
		now.Add(-15 * time.Hour):     "Today",
		now.Add(-15*time.Hour - 1e9): "Yesterday",
	} {
		if got := dayLabel(in, now); got != want {
			t.Errorf("%v: %q, want %q", in, got, want)
		}
	}
}
