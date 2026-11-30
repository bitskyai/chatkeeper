//go:build !noslack && !windows

package web

import (
	"encoding/json"
	"html"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/cleanup"
)

// A workspace that deletes by a batch schedule from its configuration file
// shows what each run did where people look: Recent on the dashboard and
// Rules, a problem card when the last run failed, and every reason on Logs.

const scheduleCleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, every_hours: 1, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}"

// shown is the page's text as a person reads it.
func shown(page string) string { return html.UnescapeString(visible(page)) }

func newScheduleFixture(t *testing.T) *builtinFixture {
	f := newBuiltinFixtureWith(t, `{mode: builtin, delete: {enabled: false}}`, func(f *builtinFixture) {
		f.cleanup = scheduleCleanup
	})
	f.react("wastebasket", "UOWNER", true)
	f.react("white_check_mark", "UOWNER", true)
	f.waitArchived()
	return f
}

// scheduledRunOf records a finished scheduled run with one result for the
// fixture's thread.
func scheduledRunOf(t *testing.T, f *builtinFixture, at time.Time, status, reason string, results ...cleanup.Result) {
	t.Helper()
	report := cleanup.Report{Workspace: "fixture", Enabled: true, Applied: true, Threads: []cleanup.Thread{{Channel: builtinKey.Channel, RootTS: builtinKey.RootTS, Status: status, Reason: reason, Results: results}}}
	b, _ := json.Marshal(report)
	if _, e := f.a.db.Exec("INSERT INTO cleanup_runs(workspace,at,report,status,source) VALUES('fixture',?,?,'complete',?)", at.Unix(), string(b), sourceSchedule); e != nil {
		t.Fatal(e)
	}
}

func TestScheduledDeleteShowsOnRecentAndLogs(t *testing.T) {
	f := newScheduleFixture(t)
	send := f.session()
	if page := shown(send("GET", "/", nil).Body.String()); strings.Contains(page, "by schedule") || strings.Contains(page, "scheduled delete") {
		t.Fatal("schedule shown before it ran", page)
	}
	f.a.runScheduledCleanup(f.a.ctx, time.Now().Add(3*time.Hour))
	var source, raw string
	if e := f.a.db.QueryRow("SELECT source,report FROM cleanup_runs WHERE workspace='fixture'").Scan(&source, &raw); e != nil || source != sourceSchedule {
		t.Fatal("scheduled run not marked", source, e)
	}
	if !strings.Contains(raw, `"status":"deleted"`) {
		t.Fatal("fixture thread not deleted by the schedule", raw)
	}
	for _, path := range []string{"/", "/workflow?workspace=fixture"} {
		page := shown(send("GET", path, nil).Body.String())
		if !strings.Contains(page, "Deleted ✓ (1 message) · by schedule") {
			t.Fatalf("%s lacks the scheduled result: %s", path, page)
		}
		if strings.Contains(page, "scheduled delete couldn't") {
			t.Fatalf("%s shows a problem after a run that worked: %s", path, page)
		}
		if m := bannedOn(path).FindString(offNav(page)); m != "" {
			t.Fatalf("%s shows %q", path, m)
		}
	}
	logs := shown(send("GET", "/activity", nil).Body.String())
	for _, want := range []string{"Scheduled deletes", "deleted 1 thread (1 message)"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("Logs lacks %q: %s", want, logs)
		}
	}
}

func TestScheduledDeleteFailureRaisesProblem(t *testing.T) {
	f := newScheduleFixture(t)
	send := f.session()
	// No token to delete with: the run fails as a whole.
	t.Setenv("WORKFLOW_DELETE_TOKEN", "")
	f.a.runScheduledCleanup(f.a.ctx, time.Now().Add(3*time.Hour))
	raw := send("GET", "/", nil).Body.String()
	page := shown(raw)
	if !strings.Contains(page, "The scheduled delete couldn't run: ChatKeeper has no working token to delete with.") || !strings.Contains(page, "Needs attention") {
		t.Fatal("no problem card for a failed scheduled run", page)
	}
	if !strings.Contains(raw, `href="`+strings.ReplaceAll(connectURL("fixture"), "&", "&amp;")+`">Paste your token</a>`) {
		t.Fatal("problem card lacks its fix", raw)
	}
	// One fix per card: the failed run's, and the older settings' own.
	if n := strings.Count(raw, `class="problem"`); n != 2 {
		t.Fatal("want the scheduled card next to the older-settings card", n)
	}
	logs := shown(send("GET", "/activity", nil).Body.String())
	if !strings.Contains(logs, "Scheduled deletes") || !strings.Contains(logs, "deletion credential missing or invalid") {
		t.Fatal("Logs lacks the failed run", logs)
	}
	// The next run that works clears the card.
	t.Setenv("WORKFLOW_DELETE_TOKEN", "xoxb-synthetic")
	f.a.runScheduledCleanup(f.a.ctx, time.Now().Add(6*time.Hour))
	page = shown(send("GET", "/", nil).Body.String())
	if strings.Contains(page, "scheduled delete couldn't") || !strings.Contains(page, "Deleted ✓ (1 message) · by schedule") {
		t.Fatal("card stayed, or the result is missing, after a run that worked", page)
	}
}

func TestScheduledThreadResultsInWords(t *testing.T) {
	f := newScheduleFixture(t)
	send := f.session()
	now := time.Now()
	keptReason := "kept: 1 of 4 messages (from 1 person) can't be deleted with the current access, so nothing in this thread was deleted: message belongs to another author; admin/owner opt-in required"
	scheduledRunOf(t, f, now.Add(-3*time.Hour), "kept", keptReason)
	page := shown(send("GET", "/", nil).Body.String())
	if !strings.Contains(page, "Kept in Slack: has messages from other people, which you can't delete · by schedule") || strings.Contains(page, "scheduled delete couldn't") {
		t.Fatal("kept thread not explained, or shown as a failure", page)
	}
	scheduledRunOf(t, f, now.Add(-2*time.Hour), "refused", "cleanup API refused; pending retained", cleanup.Result{TS: builtinKey.RootTS, Status: "refused"})
	raw := send("GET", "/", nil).Body.String()
	page = shown(raw)
	for _, want := range []string{"Not deleted ✗ Slack refused · by schedule", "The scheduled delete couldn't delete 1 thread.", "Needs attention"} {
		if !strings.Contains(page, want) {
			t.Fatalf("dashboard lacks %q: %s", want, page)
		}
	}
	if !strings.Contains(raw, `href="/activity#scheduled-fixture">See details</a>`) {
		t.Fatal("failure card does not lead to Logs", raw)
	}
	logs := send("GET", "/activity", nil).Body.String()
	if !strings.Contains(logs, `id="scheduled-fixture"`) || !strings.Contains(logs, "cleanup API refused; pending retained") || !strings.Contains(shown(logs), "1 failed") {
		t.Fatal("Logs lacks the thread's reason", shown(logs))
	}
	// Unmarked threads are not news, and a thread already gone says so
	// without crediting the schedule.
	scheduledRunOf(t, f, now.Add(-time.Hour), "cleaned", "")
	page = shown(send("GET", "/workflow?workspace=fixture", nil).Body.String())
	if !strings.Contains(page, "Deleted ✓") || strings.Contains(page, "by schedule") {
		t.Fatal("already-deleted thread shown wrongly", page)
	}
	if page = shown(send("GET", "/", nil).Body.String()); strings.Contains(page, "scheduled delete couldn't") {
		t.Fatal("card stayed after a later run without failures", page)
	}
	// With the schedule stopped, an old failure is no longer a problem.
	scheduledRunOf(t, f, now, "blocked", "archive incomplete: 1 file")
	if page = shown(send("GET", "/", nil).Body.String()); !strings.Contains(page, "The scheduled delete couldn't delete 1 thread.") {
		t.Fatal("failed thread raised no card", page)
	}
	rulesPost(t, f, url.Values{"delete": {"off"}})
	if page = shown(send("GET", "/", nil).Body.String()); strings.Contains(page, "scheduled delete couldn't") || strings.Contains(page, "Not deleted ✗") {
		t.Fatal("stopped schedule still reports a failure", page)
	}
}

func TestScheduledKinds(t *testing.T) {
	cases := []struct {
		status, reason, kind, chip string
	}{
		{"deleted", "", schedDeleted, "Deleted ✓ (2 messages) · by schedule"},
		{"cleaned", "", schedCleaned, "Deleted ✓"},
		{"deferred", "thread is too recent; eligible at 2030-01-02T03:04:05Z", schedWaiting, "Deleting at a later scheduled run ⏳"},
		{"rate-limited", "cleanup rate limited; resume later", schedWaiting, "Deleting at a later scheduled run ⏳"},
		{"partial", "cleanup API refused; pending retained", schedFailed, "Not deleted ✗ Slack refused · by schedule"},
		{"blocked", "archive incomplete: 1 file", schedFailed, "Not deleted ✗ its saved copy is incomplete · by schedule"},
		{"blocked", "archived owner trigger missing: add the delete-approval reaction as a listed owner, then refresh the archive", schedUnmarked, ""},
		{"dry-run", "", schedUnmarked, ""},
	}
	for _, c := range cases {
		th := cleanup.Thread{Status: c.status, Reason: c.reason}
		if c.status == "deleted" {
			th.Results = []cleanup.Result{{Status: "deleted"}, {Status: "deleted"}}
		}
		kind := scheduledKind(th)
		if kind != c.kind {
			t.Errorf("%s (%s): kind %q want %q", c.status, c.reason, kind, c.kind)
		}
		chip, ok := scheduledChip("Slack", &scheduledOutcome{kind: kind, reason: c.reason, deleted: deletedCount(th)}, true)
		if chip.Text != c.chip || ok != (c.chip != "") {
			t.Errorf("%s (%s): chip %q want %q", c.status, c.reason, chip.Text, c.chip)
		}
		if m := banned.FindString(chip.Text); m != "" {
			t.Errorf("chip shows %q", m)
		}
	}
}
