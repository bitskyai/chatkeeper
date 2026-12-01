//go:build !noslack && !windows

package web

import (
	"fmt"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi/pluginapitest"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// simpleRule is the shape the three-screen setup writes.
const simpleTrigger = "{reactions: [file_cabinet], match: any, who: owner, owners: [UOWNER]}"
const simpleCleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER], reactions: [file_cabinet]}}"
const simpleWorkflow = "{mode: builtin, save_file: {enabled: true, format: markdown}, delete: {enabled: true, undo_minutes: 1, in_thread: true}}"

func newRulesFixture(t *testing.T) (*builtinFixture, func(method, path string, v url.Values) *http.Response, string) {
	f := newBuiltinFixtureWith(t, simpleWorkflow, func(f *builtinFixture) {
		f.trigger, f.cleanup = simpleTrigger, simpleCleanup
		ownerToken(t, f)
	})
	send := f.session()
	w := send("GET", "/workflow?workspace=fixture", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	csrf := csrfOf(t, w.Body.String())
	return f, func(method, path string, v url.Values) *http.Response {
		if v == nil {
			v = url.Values{}
		}
		if method == "POST" {
			v.Set("csrf", csrf)
		}
		return send(method, path, v).Result()
	}, csrf
}

// ownerToken makes the deletion token the installer's own user token.
func ownerToken(t *testing.T, f *builtinFixture) {
	t.Setenv("WORKFLOW_DELETE_TOKEN", "xoxp-synthetic-owner")
	f.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "xoxp-") {
			w.Header().Set("X-OAuth-Scopes", "chat:write,users:read,channels:history,groups:history")
			fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UOWNER"}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UBOT","bot_id":"BFIXTURE"}`)
	}
}

func body(t *testing.T, r *http.Response) string {
	t.Helper()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, e := r.Body.Read(buf)
		b.Write(buf[:n])
		if e != nil {
			break
		}
	}
	return b.String()
}

// The words and shapes design §6.2 keeps off the simple pages.
var banned = regexp.MustCompile(`(?i:\b(?:cleanup|approval|workflow|source|trigger)\b)|\b[TCUBAFDGW][A-Z0-9]*[0-9][A-Z0-9]*\b|\b[0-9]{10}\.[0-9]{6}\b|\b[a-z][a-z_.]*:(?:read|write|history|join|manage)\b`)

// navLinks is the main navigation, as HTML or as the text left of it.
// "Workflow" there is the name of a page; anywhere else on a simple page
// the word is still one of the banned ones, so the checks read a page
// through offNav.
var navLinks = regexp.MustCompile(`Home(?:</a><a href="/workflow">|\s*)Workflow(?:</a><a href="/threads">|\s*)Saved threads(?:</a><a href="/activity">|\s*)Activity(?:</a><a href="/settings/">|\s*)Settings`)

// offNav removes the navigation's link names, and nothing else, from a page.
func offNav(page string) string { return navLinks.ReplaceAllString(page, "") }

func TestOffNavRemovesOnlyTheNavigation(t *testing.T) {
	html := `<nav aria-label="Main"><a href="/">Home</a><a href="/workflow">Workflow</a><a href="/threads">Saved threads</a><a href="/activity">Activity</a><a href="/settings/">Settings</a></nav><h1>Rules</h1>`
	for _, page := range []string{html, visible(html), "Home\nWorkflow\nSaved threads\nActivity\nSettings\nRules"} {
		if got := offNav(page); strings.Contains(got, "Workflow") || !strings.Contains(got, "Rules") || banned.MatchString(visible(got)) {
			t.Errorf("%q became %q", page, got)
		}
	}
	for _, page := range []string{"Your workflow", "Open Workflow", "the trigger emoji", `<a href="/workflow">Workflow</a>`, "Home Workflow steps"} {
		if !banned.MatchString(visible(offNav(page))) {
			t.Errorf("%q is allowed outside the navigation", page)
		}
	}
}

// visible strips tags, scripts and attributes so only the copy is checked.
func visible(html string) string {
	html = regexp.MustCompile(`(?s)<script.*?</script>|<[^>]*>`).ReplaceAllString(html, " ")
	return html
}

func TestRulesSentenceAndDeleteToggle(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	page := body(t, do("GET", "/workflow?workspace=fixture", nil))
	for _, want := range []string{`data-flow="simple"`, "<h1>Workflow</h1>", "react with", "ChatKeeper saves the whole thread to", "and deletes it from Slack after", `role="switch" aria-checked="true"`, "Starts when", "Save the thread", "Make a thread file", "Recent"} {
		if !strings.Contains(page, want) {
			t.Fatalf("Rules lacks %q", want)
		}
	}
	if m := rebuiltBanned.FindString(visible(offNav(page))); m != "" {
		t.Fatalf("Rules shows %q", m)
	}
	// Turning delete off saves at once and the sentence says so.
	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"delete": {"off"}}))
	if !strings.Contains(page, "and leaves it in Slack.") || !strings.Contains(page, `aria-checked="false"`) {
		t.Fatal("delete off not shown")
	}
	if f.workspace().Workflow.Delete.Enabled {
		t.Fatal("delete still on")
	}
	// Turning it on needs the consent.
	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"delete": {"on"}}))
	if !strings.Contains(page, "Confirm that marked threads will be deleted") || f.workspace().Workflow.Delete.Enabled {
		t.Fatal("delete turned on without consent")
	}
	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"delete": {"on"}, "consent": {"1"}}))
	ws := f.workspace()
	if !deleteOn(ws) || ws.Workflow.Delete.Undo != time.Minute || !strings.Contains(page, "Delete is on.") {
		t.Fatal("delete not on after consent", ws.Workflow.Delete, visible(page))
	}
	// Minutes come from the listed values only.
	if page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"delete": {"on"}, "minutes": {"7"}})); !strings.Contains(page, "Choose one of the listed times.") {
		t.Fatal("unlisted minutes accepted")
	}
	body(t, do("POST", "/workflow?workspace=fixture", url.Values{"delete": {"on"}, "minutes": {"10"}}))
	if f.workspace().Workflow.Delete.Undo != 10*time.Minute {
		t.Fatal("minutes not saved")
	}
}

// Anyone saves; only the installer and chosen people delete.
func TestRulesAnyoneSavesOnlyOwnersDelete(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	page := body(t, do("POST", "/workflow?workspace=fixture", url.Values{"who_changed": {"1"}, "who": {"any"}, "delete": {"on"}}))
	if !strings.Contains(page, "only when the reaction is from you") {
		t.Fatal("anyone clause missing")
	}
	ws := f.workspace()
	if ws.Trigger.Who != "any" || ws.CleanupApproval().Who != "owner" || strings.Join(ws.CleanupApproval().Owners, ",") != "UOWNER" {
		t.Fatal("anyone may delete", ws.Trigger, ws.CleanupApproval())
	}
	// A chosen person deletes too, after the confirmation.
	f.a.probeMu.Lock()
	f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: []pluginapi.Choice{{ID: "UOWNER", Label: "Owner"}, {ID: "UANA", Label: "Ana"}}}}
	f.a.probeMu.Unlock()
	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"who_changed": {"1"}, "who": {"people"}, "owners": {"UANA"}, "delete": {"on"}}))
	if !strings.Contains(page, "Ana will be able to delete threads by reacting.") || !strings.Contains(page, "data-owners-continue") || strings.Contains(strings.Join(f.workspace().CleanupApproval().Owners, ","), "UANA") {
		t.Fatal("no confirmation for the added person")
	}
	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"who_changed": {"1"}, "owners_consent": {"1"}, "who": {"people"}, "owners": {"UANA"}, "delete": {"on"}}))
	if !strings.Contains(page, "Ana can also delete threads by reacting.") {
		t.Fatal("no note for the added person")
	}
	ws = f.workspace()
	if ws.Trigger.Who != "owner" || strings.Join(ws.CleanupApproval().Owners, ",") != "UOWNER,UANA" || strings.Join(ws.Trigger.Owners, ",") != "UOWNER,UANA" {
		t.Fatal("people not saved", ws.Trigger, ws.CleanupApproval())
	}
	// Back to you only.
	body(t, do("POST", "/workflow?workspace=fixture", url.Values{"who_changed": {"1"}, "who": {"owner"}, "owners": {"UANA"}, "delete": {"on"}}))
	if ws = f.workspace(); strings.Join(ws.Trigger.Owners, ",") != "UOWNER" || strings.Join(ws.CleanupApproval().Owners, ",") != "UOWNER" {
		t.Fatal("you only not saved", ws.Trigger)
	}
	// An unknown person cannot be added by posting an id.
	body(t, do("POST", "/workflow?workspace=fixture", url.Values{"who_changed": {"1"}, "owners_consent": {"1"}, "who": {"people"}, "owners": {"UMALLORY"}, "delete": {"on"}}))
	if ws = f.workspace(); strings.Contains(strings.Join(ws.CleanupApproval().Owners, ","), "UMALLORY") {
		t.Fatal("unknown person gained delete")
	}
}

// One emoji does both; the approval follows it.
func TestRulesEmojiChangesBoth(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	body(t, do("POST", "/workflow?workspace=fixture", url.Values{"reaction": {"bookmark"}, "delete": {"on"}}))
	ws := f.workspace()
	if strings.Join(ws.Trigger.Reactions, ",") != "bookmark" || strings.Join(ws.CleanupApproval().Reactions, ",") != "bookmark" {
		t.Fatal("emoji not applied to both", ws.Trigger, ws.CleanupApproval())
	}
	if page := body(t, do("POST", "/workflow?workspace=fixture", url.Values{"reaction": {"<script>"}, "delete": {"on"}})); !strings.Contains(page, "Choose an emoji from the list.") {
		t.Fatal("bad emoji accepted")
	}
}

// Older delete settings stay as set, are listed read-only and can be
// replaced with the recommended ones after the consent.
func TestRulesLegacySettings(t *testing.T) {
	f := newBuiltinFixtureWith(t, "{mode: builtin, delete: {enabled: true, undo_minutes: 1}}", func(f *builtinFixture) {
		ownerToken(t, f)
		f.trigger = "{reactions: [white_check_mark], match: any, who: owner, owners: [UOWNER]}"
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, min_age_hours: 24, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}"
	})
	send := f.session()
	page := send("GET", "/workflow?workspace=fixture", nil).Body.String()
	for _, want := range []string{"Older settings in effect", "A separate reaction deletes a thread", "Threads wait 24 hours", "Use recommended settings"} {
		if !strings.Contains(page, want) {
			t.Fatalf("legacy view lacks %q", want)
		}
	}
	dash := send("GET", "/", nil).Body.String()
	if !strings.Contains(dash, "older delete settings (separate 🗑️ reaction, 24-hour wait)") {
		t.Fatal("dashboard does not name older settings")
	}
	csrf := csrfOf(t, page)
	// Another change keeps the older settings exactly.
	send("POST", "/workflow?workspace=fixture", url.Values{"csrf": {csrf}, "delete": {"on"}, "minutes": {"10"}})
	ws := f.workspace()
	if ws.Cleanup.MinAge != 24*time.Hour || strings.Join(ws.CleanupApproval().Reactions, ",") != "wastebasket" {
		t.Fatal("older settings changed silently", ws.Cleanup)
	}
	// Recommended without consent changes nothing.
	send("POST", "/workflow?workspace=fixture", url.Values{"csrf": {csrf}, "delete": {"on"}, "recommended": {"1"}})
	if f.workspace().Cleanup.MinAge != 24*time.Hour {
		t.Fatal("recommended applied without consent")
	}
	if p := send("POST", "/workflow?workspace=fixture", url.Values{"csrf": {csrf}, "delete": {"on"}, "recommended": {"1"}, "consent": {"1"}}).Body.String(); !strings.Contains(p, "Saved.") {
		t.Fatal(visible(p))
	}
	ws = f.workspace()
	if ws.Cleanup.MinAge != 0 || strings.Join(ws.CleanupApproval().Reactions, ",") != "white_check_mark" || len(legacySettings(ws)) != 0 {
		t.Fatal("recommended settings not applied", ws.Cleanup, ws.CleanupApproval())
	}
}

// Old pages and form posts redirect to Rules without running old actions.
func TestOldPagesRedirectToRules(t *testing.T) {
	f := newBuiltinFixture(t, "")
	send := f.session()
	before, err := os.ReadFile(f.a.opts.Config)
	if err != nil {
		t.Fatal(err)
	}
	csrf := csrfOf(t, send("GET", "/workflow?workspace=fixture", nil).Body.String())
	for _, method := range []string{"GET", "POST"} {
		for _, path := range []string{"/settings/cleanup?workspace=fixture", "/settings/workflow?workspace=fixture", "/cleanup/?workspace=fixture", "/legacy/settings/cleanup?workspace=fixture", "/legacy/settings/workflow?workspace=fixture", "/legacy/cleanup/?workspace=fixture", "/cleanup/preview?workspace=fixture", "/cleanup/apply?workspace=fixture"} {
			w := send(method, path, url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"disable"}})
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/workflow?workspace=fixture" {
				t.Fatal(path, w.Code, w.Header())
			}
		}
	}

	after, err := os.ReadFile(f.a.opts.Config)
	if err != nil || string(before) != string(after) {
		t.Fatal("old route changed configuration", err)
	}
	var runs int
	if err := f.a.db.QueryRow("SELECT COUNT(*) FROM cleanup_runs").Scan(&runs); err != nil || runs != 0 {
		t.Fatal("old route started cleanup", runs, err)
	}

	for _, path := range []string{"/settings/integrations?workspace=fixture", "/settings/advanced?workspace=fixture"} {
		if w := send("GET", path, nil); w.Code != 200 {
			t.Fatal(path, w.Code)
		}
	}
}

// The dashboard reads as one glance: status word, the sentence with Edit
// rule, problem cards and sentence rows; the technical parts are on Logs.
func TestDashboardOneGlance(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	page := body(t, do("GET", "/", nil))
	for _, want := range []string{`data-flow="simple"`, "Working · instant", "Edit rule", "ChatKeeper saves the whole thread to", `<a href="/">Home</a><a href="/workflow">Workflow</a><a href="/threads">Saved threads</a><a href="/activity">Activity</a><a href="/settings/">Settings</a>`} {
		if !strings.Contains(page, want) {
			t.Fatalf("dashboard lacks %q: %s", want, visible(page))
		}
	}
	// "Workflow" is on the page once, as the navigation's link to the page.
	for _, gone := range []string{"Check now", "Technical log", "Workflow", "Cleanup"} {
		if strings.Contains(offNav(page), gone) {
			t.Fatalf("dashboard still shows %q", gone)
		}
	}
	if m := banned.FindString(visible(offNav(page))); m != "" {
		t.Fatalf("dashboard shows %q", m)
	}
	logs := body(t, do("GET", "/activity", nil))
	if !strings.Contains(logs, "Check now") || !strings.Contains(logs, "Technical log") {
		t.Fatal("Logs lacks Check now or the technical log")
	}
	// The brake asks on the dashboard, with both decisions.
	f.a.tripBrake("fixture", 23)
	page = body(t, do("GET", "/", nil))
	if !strings.Contains(page, "23 threads are queued for deletion.") || !strings.Contains(page, ">Delete them<") || !strings.Contains(page, ">Keep them all<") || !strings.Contains(page, "Needs attention") {
		t.Fatal("brake card missing")
	}
	r := do("POST", "/workflow/brake?workspace=fixture", url.Values{"action": {"keep"}})
	if r.StatusCode != http.StatusSeeOther {
		t.Fatal(r.StatusCode)
	}
	if tripped, _ := f.a.brake("fixture"); tripped {
		t.Fatal("brake not decided")
	}
}

func TestRecentChipsInWords(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	cases := []struct {
		s    stepState
		want string
	}{
		{stepState{Status: statusDone, Deleted: 4}, "Deleted ✓ (4 messages)"},
		{stepState{Status: statusScheduled, Due: now.Add(45 * time.Second).Unix()}, "Deleting in 45 seconds ⏳"},
		{stepState{Status: statusScheduled, Due: now.Add(8 * time.Minute).Unix()}, "Deleting in 8 min ⏳"},
		{stepState{Status: statusSkipped, Error: keptBefore}, "Kept in Slack: reacted before delete was turned on"},
		{stepState{Status: statusSkipped, Error: keptChecking}, "Kept in Slack: it was marked while ChatKeeper was still checking this channel after the rule changed"},
		{stepState{Status: statusSkipped, Error: keptOne}, "Kept in Slack: you chose to keep it"},
		{stepState{Status: statusWaiting, Error: errDeleteCancelled.Error()}, "Kept in Slack: the reaction was removed"},
		{stepState{Status: statusWaiting, Error: "archive reaction removed; delete cancelled"}, "Kept in Slack: the reaction was removed"},
		{stepState{Status: statusSkipped, Error: "kept: 1 of 4 messages (from 1 person) can't be deleted with the current access, so nothing in this thread was deleted: message belongs to another author; admin/owner opt-in required"}, "Kept in Slack: has messages from other people, which you can't delete"},
		{stepState{Status: statusWaiting, Error: "waiting for a cleanup owner's delete-approval reaction"}, "Kept in Slack: only you and the people you chose can delete by reacting"},
		{stepState{Status: statusHeld, Error: heldReason}, "Waiting for your decision ⏳"},
	}
	for _, c := range cases {
		got := deleteChip("Slack", &c.s, now)
		if got.Text != c.want {
			t.Errorf("%+v: got %q want %q", c.s, got.Text, c.want)
		}
		if m := banned.FindString(got.Text); m != "" {
			t.Errorf("chip shows %q", m)
		}
	}
}

// A workspace whose only person is the installer still has apps and bots
// to choose in the people picker, so "You and these people" stays usable
// and the picker says what there is.
func TestRulesNoOtherPeople(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	const note = "No other people in this workspace yet."
	disabled := regexp.MustCompile(`name="who" value="people"[^>]* disabled`)
	f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: []pluginapi.Choice{{ID: "UOWNER", Label: "Owner"}}}}
	page := body(t, do("GET", "/workflow?workspace=fixture", nil))
	if strings.Contains(page, note) || disabled.MatchString(page) || !strings.Contains(page, `data-people-picker data-name="owners"`) {
		t.Fatal("sole person: the picker must stay usable", page)
	}
	f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: []pluginapi.Choice{{ID: "UOWNER", Label: "Owner"}, {ID: "UANA", Label: "Ana"}}}}
	page = body(t, do("GET", "/workflow?workspace=fixture", nil))
	if strings.Contains(page, note) || disabled.MatchString(page) || !strings.Contains(page, `data-people-picker data-name="owners"`) {
		t.Fatal("with another person the choice must stay usable", page)
	}
}

// The mode chosen wins on the Workflow page: people still ticked when the
// person is back on "You" are not saved, with or without the confirmation.
func TestRulesYouIgnoresTickedPeople(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	f.a.probeMu.Lock()
	f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: []pluginapi.Choice{{ID: "UOWNER", Label: "Owner"}, {ID: "UANA", Label: "Ana"}, {ID: "UBEN", Label: "Ben"}}}}
	f.a.probeMu.Unlock()
	for _, form := range []url.Values{
		{"who_changed": {"1"}, "who": {"owner"}, "owners": {"UANA", "UBEN"}, "delete": {"on"}},
		{"who_changed": {"1"}, "owners_consent": {"1"}, "who": {"owner"}, "owners": {"UANA", "UBEN"}, "delete": {"on"}},
	} {
		page := body(t, do("POST", "/workflow?workspace=fixture", form))
		ws := f.workspace()
		if strings.Join(ws.Trigger.Owners, ",") != "UOWNER" || strings.Join(ws.CleanupApproval().Owners, ",") != "UOWNER" || ws.Trigger.Who != "owner" {
			t.Fatalf("ticked people saved under You: %+v %+v", ws.Trigger, ws.CleanupApproval())
		}
		if strings.Contains(page, `name="owners" value="UANA" checked`) || strings.Contains(page, "will be able to delete threads by reacting.") {
			t.Fatal("ticked people shown or asked about under You")
		}
	}
}

// R24 on save: the app's own bot is refused as an actor on the Workflow
// page, by the ids its token answered with and whatever it is called, and
// nothing is written. Under "You" a tick chooses nobody, so that saves.
func TestRulesRefuseOwnBotAsActor(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	useFakeFacts(t, f, pluginapitest.NewFakeFacts(pluginapi.WorkspaceFacts{
		Self: []string{"BFIXTURE", "UFIXTURESELF"},
		People: []pluginapi.Person{
			{ID: "UANA", Label: "Ana", Kind: pluginapi.KindPerson},
			// A stale snapshot may still carry it, renamed.
			{ID: "UFIXTURESELF", Label: "Renamed archive helper", Kind: pluginapi.KindBot},
		},
	}))
	f.a.probeMu.Lock()
	f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: []pluginapi.Choice{{ID: "UOWNER", Label: "Owner"}, {ID: "UANA", Label: "Ana"}}}}
	f.a.probeMu.Unlock()
	before := f.workspace()
	for _, form := range []url.Values{
		{"who_changed": {"1"}, "owners_consent": {"1"}, "who": {"people"}, "owners": {"UANA", "UFIXTURESELF"}, "delete": {"on"}},
		{"who_changed": {"1"}, "who": {"people"}, "owners": {"UFIXTURESELF"}, "delete": {"on"}},
		{"who_changed": {"1"}, "owners_consent": {"1"}, "who": {"any"}, "owners": {"BFIXTURE"}, "delete": {"on"}},
	} {
		page := body(t, do("POST", "/workflow?workspace=fixture", form))
		if !strings.Contains(visible(page), "ChatKeeper itself can't be chosen") && !strings.Contains(visible(page), "ChatKeeper itself can&#39;t be chosen") {
			t.Fatalf("%v: own bot not refused", form)
		}
		if strings.Contains(page, "UFIXTURESELF will be able") || strings.Contains(page, "data-owners-continue") {
			t.Fatalf("%v: asked to confirm the own bot", form)
		}
		ws := f.workspace()
		if strings.Join(ws.Trigger.Owners, ",") != strings.Join(before.Trigger.Owners, ",") || ws.Trigger.Who != before.Trigger.Who || strings.Join(ws.CleanupApproval().Owners, ",") != strings.Join(before.CleanupApproval().Owners, ",") {
			t.Fatalf("%v: a refused save wrote %+v %+v", form, ws.Trigger, ws.CleanupApproval())
		}
	}
	// Another app is a fine choice, and so is "You" with the box left ticked.
	body(t, do("POST", "/workflow?workspace=fixture", url.Values{"who_changed": {"1"}, "owners_consent": {"1"}, "who": {"people"}, "owners": {"UANA"}, "delete": {"on"}}))
	if got := strings.Join(f.workspace().CleanupApproval().Owners, ","); got != "UOWNER,UANA" {
		t.Fatal("a person was refused:", got)
	}
	body(t, do("POST", "/workflow?workspace=fixture", url.Values{"who_changed": {"1"}, "who": {"owner"}, "owners": {"UFIXTURESELF"}, "delete": {"on"}}))
	if got := strings.Join(f.workspace().CleanupApproval().Owners, ","); got != "UOWNER" {
		t.Fatal("You with a stale tick:", got)
	}
}
