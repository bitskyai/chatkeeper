//go:build !noslack && !windows

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

const (
	keepButton      = `name="action" value="keep">Keep in Slack</button>`
	deleteNowButton = `name="action" value="delete_now">Delete now</button>`
)

// runForm is the row form on page that posts action for the fixture thread,
// or "" when the page has none.
func runForm(page, action string) string {
	for _, form := range strings.Split(page, "<form ")[1:] {
		form, _, _ = strings.Cut(form, "</form>")
		if strings.Contains(form, `action="/workflow/run"`) && strings.Contains(form, `name="action" value="`+action+`"`) {
			return form
		}
	}
	return ""
}

// A thread waiting in its undo window offers Keep and Delete now on its
// Activity row and on Recent (Home, Workflow), without being a problem;
// once it is kept or deleted the buttons are gone.
func TestActivityScheduledRowOffersKeepAndDeleteNow(t *testing.T) {
	for _, action := range []string{runKeep, runDeleteNow} {
		t.Run(action, func(t *testing.T) {
			f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, delete: {enabled: true, undo_minutes: 60}}`)
			send := f.session()
			f.react("white_check_mark", "UOWNER", true)
			f.react("wastebasket", "UOWNER", true)
			f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
			raw := send("GET", "/activity", nil).Body.String()
			feed := feedOf(raw)
			if !strings.Contains(feed, "Deleting in") || !strings.Contains(raw, keepButton) || !strings.Contains(raw, deleteNowButton) {
				t.Fatalf("scheduled row lacks Keep / Delete now: %s", feed)
			}
			for _, act := range []string{runKeep, runDeleteNow} {
				form := runForm(raw, act)
				for _, want := range []string{`method="post"`, `name="csrf" value="` + csrfOf(t, raw) + `"`, `name="workspace" value="fixture"`, `name="channel" value="CFIXTURE"`, `name="root" value="` + builtinRoot + `"`} {
					if !strings.Contains(form, want) {
						t.Fatalf("%s form lacks %s: %s", act, want, form)
					}
				}
			}
			// The buttons show without opening the row, and waiting is not a problem.
			if strings.Contains(feed, "Needs you") || strings.Contains(raw, "problem-run") || !strings.Contains(raw, `<details class="run" open>`) {
				t.Fatalf("a thread waiting in its undo window reads as a problem, or its row is closed: %s", feed)
			}
			if got := send("GET", "/activity?show=problems", nil).Body.String(); !strings.Contains(feedOf(got), "Nothing matches these filters.") || runForm(got, runKeep) != "" {
				t.Fatal("a waiting thread is listed under Problems only")
			}
			for _, path := range []string{"/", "/workflow?workspace=fixture"} {
				if page := send("GET", path, nil).Body.String(); !strings.Contains(page, keepButton) || !strings.Contains(page, deleteNowButton) || !strings.Contains(runForm(page, runDeleteNow), `name="root" value="`+builtinRoot+`"`) {
					t.Fatalf("%s: Recent row lacks Keep / Delete now", path)
				}
			}

			res := send("POST", "/workflow/run", url.Values{"csrf": {csrfOf(t, raw)}, "workspace": {"fixture"}, "channel": {"CFIXTURE"}, "root": {builtinRoot}, "action": {action}})
			if res.Code != http.StatusSeeOther {
				t.Fatal(action, res.Code, res.Body.String())
			}
			want := "Kept in Slack: you chose to keep it"
			if action == runDeleteNow {
				f.waitRun("deleted", stepIs(stepDelete, statusDone))
				want = "Deleted ✓"
			}
			for _, path := range []string{"/activity", "/", "/workflow?workspace=fixture"} {
				page := send("GET", path, nil).Body.String()
				if !strings.Contains(shown(page), want) {
					t.Fatalf("%s lacks %q after %s", path, want, action)
				}
				if runForm(page, runKeep) != "" || runForm(page, runDeleteNow) != "" {
					t.Fatalf("%s still offers Keep or Delete now after %s", path, action)
				}
			}
			if feed := feedOf(send("GET", "/activity", nil).Body.String()); strings.Contains(feed, "Needs you") {
				t.Fatal("a settled thread needs nobody", feed)
			}
		})
	}
}

// A row action returns to the page it was clicked on.
func TestRunActionReturnsToActivity(t *testing.T) {
	for referer, want := range map[string]string{
		"http://127.0.0.1/activity":                         "/activity#workspace-fixture",
		"http://127.0.0.1/activity?when=today&q=notes":      "/activity?q=notes&when=today#workspace-fixture",
		"http://127.0.0.1/workflow?workspace=fixture":       "/workflow?workspace=fixture",
		"http://127.0.0.1/":                                 "/#workspace-fixture",
		"":                                                  "/#workspace-fixture",
		"http://127.0.0.1/activity?download=1":              "/activity#workspace-fixture",
		"http://127.0.0.1/activity?lines=1&filter=x&when=x": "/activity#workspace-fixture",
		"http://127.0.0.1/activity?show=problems":           "/activity?show=problems#workspace-fixture",
		"http://127.0.0.1/activity?show=waiting&page=3&q=x": "/activity?page=3&show=waiting#workspace-fixture",
	} {
		r := httptest.NewRequest("POST", "http://127.0.0.1/workflow/run", nil)
		if referer != "" {
			r.Header.Set("Referer", referer)
		}
		if got := back(r, "fixture"); got != want {
			t.Errorf("from %q: back to %q, want %q", referer, got, want)
		}
	}
}

// A thread saved while Delete is off says it stayed and why, calmly: no
// problem, no delete buttons, no countdown.
func TestActivityDeleteOffRowSaysWhy(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, delete: {enabled: false}}`)
	send := f.session()
	f.react("wastebasket", "UOWNER", true)
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("file written", stepIs(stepSave, statusDone))
	const chip = "Kept in Slack: Delete is off"
	raw := send("GET", "/activity", nil).Body.String()
	feed := feedOf(raw)
	if !strings.Contains(raw, `<span class="rchip rchip-kept"`) || strings.Count(feed, chip) != 2 {
		t.Fatalf("delete-off row lacks its chip and line %q: %s", chip, feed)
	}
	if strings.Contains(feed, "Needs you") || strings.Contains(raw, "problem-run") || strings.Contains(feed, "Deleting") {
		t.Fatalf("delete-off row reads as a problem or a pending delete: %s", feed)
	}
	if runForm(raw, runKeep) != "" || runForm(raw, runDeleteNow) != "" {
		t.Fatal("delete-off row offers delete buttons")
	}
	if got := feedOf(send("GET", "/activity?show=problems", nil).Body.String()); !strings.Contains(got, "Nothing matches these filters.") || strings.Contains(got, chip) {
		t.Fatalf("delete-off row is listed under Problems only: %s", got)
	}
	for _, path := range []string{"/", "/workflow?workspace=fixture"} {
		page := send("GET", path, nil).Body.String()
		if !strings.Contains(shown(page), chip) || runForm(page, runKeep) != "" || runForm(page, runDeleteNow) != "" {
			t.Fatalf("%s: Recent row lacks %q, or offers delete buttons", path, chip)
		}
	}

	// Delete turned on later: the row now says the thread was marked before
	// that, in the existing words, and no longer that Delete is off.
	f.editConfig("delete: {enabled: false}", "delete: {enabled: true, undo_minutes: 60}")
	f.waitRun("kept as marked before", stepIs(stepDelete, statusSkipped))
	feed = feedOf(send("GET", "/activity", nil).Body.String())
	if strings.Contains(feed, "Delete is off") || !strings.Contains(feed, "Kept in Slack: reacted before delete was turned on") {
		t.Fatalf("after Delete is turned on: %s", feed)
	}
}

// The Delete-is-off chip is only said where it is true: the built-in
// workflow with nothing else deleting.
func TestDeleteOffChipOnlyWhenNothingDeletes(t *testing.T) {
	ws := func(edit func(*pluginapi.Workspace)) pluginapi.Workspace {
		w := pluginapi.Workspace{}
		w.Cleanup.Enabled = true
		if edit != nil {
			edit(&w)
		}
		return w
	}
	sched := &scheduledOutcome{kind: schedKept, at: time.Now()}
	for name, tc := range map[string]struct {
		ws   pluginapi.Workspace
		it   recentItem
		want bool
	}{
		"delete step off":            {ws(nil), recentItem{}, true},
		"cleanup off":                {ws(func(w *pluginapi.Workspace) { w.Workflow.Delete.Enabled = true; w.Cleanup.Enabled = false }), recentItem{}, true},
		"delete on":                  {ws(func(w *pluginapi.Workspace) { w.Workflow.Delete.Enabled = true }), recentItem{}, false},
		"delete step has a state":    {ws(nil), recentItem{steps: map[string]*stepState{stepDelete: {Status: statusSkipped, Error: keptOff}}}, false},
		"a schedule deletes":         {ws(func(w *pluginapi.Workspace) { w.Cleanup.Every = time.Hour }), recentItem{}, false},
		"a schedule acted on it":     {ws(nil), recentItem{sched: sched}, false},
		"the platform's own steps":   {ws(func(w *pluginapi.Workspace) { w.Workflow.Mode = pluginapi.WorkflowBuilder }), recentItem{}, false},
		"platform steps, cleanup on": {ws(func(w *pluginapi.Workspace) { w.Workflow.Mode = pluginapi.WorkflowBuilder; w.WorkflowSteps = true }), recentItem{}, false},
	} {
		if got := deleteIsOff(tc.ws, &tc.it); got != tc.want {
			t.Errorf("%s: deleteIsOff = %v, want %v", name, got, tc.want)
		}
	}
}

// The schedule fixture has the Delete step off but a delete schedule on:
// its rows must not claim that Delete is off.
func TestActivityScheduleRowDoesNotSayDeleteIsOff(t *testing.T) {
	f := newScheduleFixture(t)
	for _, path := range []string{"/activity", "/"} {
		if page := shown(f.session()("GET", path, nil).Body.String()); strings.Contains(page, "Delete is off") {
			t.Fatalf("%s says Delete is off while a schedule deletes", path)
		}
	}
}
