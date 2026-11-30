//go:build !noslack && !windows

package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Review of the Rules page (PR #60): Delete off stops every deletion path,
// unrelated saves never change who may delete, and no other page turns
// Delete on without the consent.

func rulesPost(t *testing.T, f *builtinFixture, v url.Values) string {
	t.Helper()
	send := f.session()
	csrf := csrfOf(t, send("GET", "/workflow?workspace=fixture", nil).Body.String())
	v.Set("csrf", csrf)
	return send("POST", "/workflow?workspace=fixture", v).Body.String()
}

// P1: Delete off disables the built-in step, the batch schedule and the
// platform's automation deletes, and calls off pending deletes.
func TestRulesDeleteOffStopsEveryPath(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{mode: builtin, delete: {enabled: true, undo_minutes: 60, marker: hourglass_flowing_sand}}`, func(f *builtinFixture) {
		ownerToken(t, f)
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, every_hours: 1, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}"
	})
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))

	page := rulesPost(t, f, url.Values{"delete": {"off"}})
	if !strings.Contains(page, "and leaves it in Slack.") || !strings.Contains(page, `aria-checked="false"`) {
		t.Fatal("delete off not shown", visible(page))
	}
	ws := f.workspace()
	if ws.Cleanup.Enabled || ws.Workflow.Delete.Enabled || deletesAny(ws) {
		t.Fatal("a deletion path is still on", ws.Cleanup, ws.Workflow.Delete)
	}
	r, _ := f.a.loadRun("fixture", builtinKey)
	if s := r.Steps[stepDelete]; s.Status != statusSkipped || s.Error != keptOff || s.Marked {
		t.Fatal("pending delete survived Delete off", s)
	}
	if f.posts("reactions.remove", "hourglass_flowing_sand") != 1 {
		t.Fatal("marker left after Delete was turned off")
	}
	f.a.runScheduledCleanup(f.a.ctx, time.Now().Add(3*time.Hour))
	var runs int
	_ = f.a.db.QueryRow("SELECT count(*) FROM cleanup_runs WHERE workspace='fixture'").Scan(&runs)
	if runs != 0 || f.fake.Calls("chat.delete") != 0 {
		t.Fatal("batch delete ran after Delete off", runs)
	}
}

// P1: a workspace that deletes only by an older batch schedule shows Delete
// on, never "leaves it", and Delete off stops the schedule.
func TestRulesLegacyScheduleIsDelete(t *testing.T) {
	f := newBuiltinFixtureWith(t, `{mode: builtin, delete: {enabled: false}}`, func(f *builtinFixture) {
		ownerToken(t, f)
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, every_hours: 24, approval: {who: owner, owners: [UOWNER], reactions: [wastebasket]}}"
	})
	page := f.session()("GET", "/workflow?workspace=fixture", nil).Body.String()
	if strings.Contains(page, "leaves it in Slack") || !strings.Contains(page, `role="switch" aria-checked="true"`) {
		t.Fatal("batch deletes shown as off", visible(page))
	}
	// An unrelated change keeps the schedule and needs no consent.
	if p := rulesPost(t, f, url.Values{"delete": {"on"}, "options": {"1"}, "notify": {"on"}}); !strings.Contains(p, "Saved.") {
		t.Fatal(visible(p))
	}
	if ws := f.workspace(); !ws.Cleanup.Enabled || ws.Cleanup.Every != 24*time.Hour {
		t.Fatal("schedule changed by an unrelated save", ws.Cleanup)
	}
	page = rulesPost(t, f, url.Values{"delete": {"off"}})
	if !strings.Contains(page, "and leaves it in Slack.") {
		t.Fatal("off not shown", visible(page))
	}
	if ws := f.workspace(); ws.Cleanup.Enabled {
		t.Fatal("batch schedule still on")
	}
}

// P1: saves that do not touch who may save never change who may delete;
// the who control adds deleters only after its confirmation.
func TestRulesSavesKeepDeleteOwners(t *testing.T) {
	f := newBuiltinFixtureWith(t, simpleWorkflow, func(f *builtinFixture) {
		ownerToken(t, f)
		f.trigger = "{reactions: [file_cabinet], match: any, who: owner, owners: [UOWNER, UANA]}"
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER, UBEN], reactions: [file_cabinet]}}"
	})
	f.a.probeMu.Lock()
	f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: []pluginapi.Choice{{ID: "UOWNER", Label: "Owner"}, {ID: "UANA", Label: "Ana"}, {ID: "UBEN", Label: "Ben"}, {ID: "UCAT", Label: "Cat"}}}}
	f.a.probeMu.Unlock()
	owners := func() string { return strings.Join(f.workspace().CleanupApproval().Owners, ",") }
	// The form posts every control, as the page does.
	for _, v := range []url.Values{
		{"delete": {"on"}, "who": {"people"}, "owners": {"UANA", "UBEN"}, "minutes": {"10"}},
		{"delete": {"on"}, "who": {"people"}, "owners": {"UANA"}, "reaction": {"bookmark"}},
		{"delete": {"on"}, "who": {"any"}, "options": {"1"}, "save_file": {"on"}},
		{"delete": {"on"}, "who": {"people"}, "owners": {"UANA"}, "recommended": {"1"}, "consent": {"1"}},
	} {
		rulesPost(t, f, v)
		if owners() != "UOWNER,UBEN" {
			t.Fatal("delete owners changed by", v, owners())
		}
	}
	if ws := f.workspace(); strings.Join(ws.Trigger.Owners, ",") != "UOWNER,UANA" || ws.Trigger.Who != "owner" {
		t.Fatal("who may save changed by unrelated saves", ws.Trigger)
	}
	// Adding a deleter through the who control asks first.
	page := rulesPost(t, f, url.Values{"delete": {"on"}, "who_changed": {"1"}, "who": {"people"}, "owners": {"UANA", "UBEN", "UCAT"}})
	if !strings.Contains(page, "Ana and Cat will be able to delete threads by reacting.") || owners() != "UOWNER,UBEN" {
		t.Fatal("deleters added without confirmation", owners(), visible(page))
	}
	rulesPost(t, f, url.Values{"delete": {"on"}, "who_changed": {"1"}, "owners_consent": {"1"}, "who": {"people"}, "owners": {"UANA", "UBEN", "UCAT"}})
	if owners() != "UOWNER,UANA,UBEN,UCAT" {
		t.Fatal("confirmed deleters not saved", owners())
	}
	// Removing people needs no confirmation.
	rulesPost(t, f, url.Values{"delete": {"on"}, "who_changed": {"1"}, "who": {"owner"}})
	if owners() != "UOWNER" || strings.Join(f.workspace().Trigger.Owners, ",") != "UOWNER" {
		t.Fatal("you only not saved", owners())
	}
}

// P1: Integrations and Advanced cannot turn Delete on; they link to Rules.
func TestIntegrationsCannotTurnDeleteOn(t *testing.T) {
	f := newBuiltinFixture(t, "")
	send := f.session()
	page := send("GET", "/settings/integrations?workspace=fixture", nil).Body.String()
	if strings.Contains(page, `name="delete_enabled"`) || !strings.Contains(page, `href="/workflow?workspace=fixture"`) {
		t.Fatal("Integrations still offers Delete")
	}
	csrf := csrfOf(t, page)
	form := url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "mode": {"builtin"}, "builtin_form": {"1"}, "trigger_reactions": {"white_check_mark"}, "match": {"any"}, "who": {"any"}, "channels": {"CFIXTURE"}, "save_format": {"markdown"}, "undo_minutes": {"0"}, "delete_enabled": {"true"}, "action": {"save"}}
	for _, path := range []string{"/settings/integrations", "/settings/advanced", "/settings/workflow"} {
		if w := send("POST", path, form); w.Code != http.StatusSeeOther {
			t.Fatal(path, w.Code, w.Body.String())
		}
		if ws := f.workspace(); ws.Workflow.Delete.Enabled {
			t.Fatal(path, "turned Delete on without the consent")
		}
	}
}

// P2, P3: the sentence names the folder in words; the dashboard has no
// session note.
func TestRulesSentenceFolderInWords(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	storage := f.workspace().Storage
	for _, path := range []string{"/workflow?workspace=fixture", "/"} {
		page := body(t, do("GET", path, nil))
		if !strings.Contains(page, "saves the whole thread to <a") && !strings.Contains(page, "saves the whole thread to <span") || !strings.Contains(page, "your ChatKeeper folder") || !strings.Contains(page, `title="`+storage+`"`) {
			t.Fatal(path, "folder not in words")
		}
		if strings.Contains(page, "saves the whole thread to <code>") || path == "/" && strings.Contains(page, "<code>"+storage+"</code>") {
			t.Fatal(path, "shows the folder path in the sentence")
		}
		if strings.Contains(page, "Sessions expire") {
			t.Fatal(path, "shows the session note")
		}
	}
}

// Round 2 P1: "You" is the person who pasted the token, never the first
// archive owner. With archive owners [Ana] and delete owners [Ben], choosing
// You must not hand Ana deletion, and the token owner is confirmed like
// anyone else newly able to delete.
func TestRulesYouIsTokenOwnerNotArchiveOwner(t *testing.T) {
	f := newBuiltinFixtureWith(t, simpleWorkflow, func(f *builtinFixture) {
		ownerToken(t, f)
		f.trigger = "{reactions: [file_cabinet], match: any, who: owner, owners: [UANA]}"
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UBEN], reactions: [file_cabinet]}}"
	})
	f.a.probeMu.Lock()
	f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: []pluginapi.Choice{{ID: "UOWNER", Label: "Owner"}, {ID: "UANA", Label: "Ana"}, {ID: "UBEN", Label: "Ben"}}}}
	f.a.probeMu.Unlock()
	deleters := func() string { return strings.Join(f.workspace().CleanupApproval().Owners, ",") }
	page := rulesPost(t, f, url.Values{"delete": {"on"}, "who_changed": {"1"}, "who": {"owner"}})
	if !strings.Contains(page, "Owner will be able to delete threads by reacting.") || deleters() != "UBEN" {
		t.Fatal("You not confirmed or changed deleters early", deleters(), visible(page))
	}
	rulesPost(t, f, url.Values{"delete": {"on"}, "who_changed": {"1"}, "owners_consent": {"1"}, "who": {"owner"}})
	if deleters() != "UOWNER" || strings.Contains(strings.Join(f.workspace().Trigger.Owners, ","), "UANA") {
		t.Fatal("You resolved to someone other than the token owner", deleters(), f.workspace().Trigger.Owners)
	}
}

// Owners the people list leaves out (a bot, a removed account) stay on the
// page, chosen in the people picker, and a save keeps them until someone
// removes them.
func TestRulesKeepsOwnersMissingFromPeopleList(t *testing.T) {
	f := newBuiltinFixtureWith(t, simpleWorkflow, func(f *builtinFixture) {
		ownerToken(t, f)
		f.trigger = "{reactions: [file_cabinet], match: any, who: owner, owners: [UOWNER, UANA, UAPP]}"
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER, UANA, UAPP], reactions: [file_cabinet]}}"
	})
	f.a.probeMu.Lock()
	f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: []pluginapi.Choice{{ID: "UOWNER", Label: "Owner"}, {ID: "UANA", Label: "Ana"}, {ID: "UCAT", Label: "Cat"}}}}
	f.a.probeMu.Unlock()
	trigger := func() string { return strings.Join(f.workspace().Trigger.Owners, ",") }
	deleters := func() string { return strings.Join(f.workspace().CleanupApproval().Owners, ",") }
	ticked := regexp.MustCompile(`class="pp-chip" data-id="([^"]+)"><input type="hidden" name="owners" value="[^"]+">`)
	page := f.session()("GET", "/workflow?workspace=fixture", nil).Body.String()
	if !strings.Contains(page, `data-id="UAPP"><input type="hidden" name="owners" value="UAPP">`) || len(ticked.FindAllString(page, -1)) != 2 {
		t.Fatal("configured owner missing from the page", visible(page))
	}
	// Save what the page shows ticked, as the browser does.
	form := url.Values{"delete": {"on"}, "who_changed": {"1"}, "who": {"people"}}
	for _, m := range ticked.FindAllStringSubmatch(page, -1) {
		form.Add("owners", m[1])
	}
	page = rulesPost(t, f, form)
	if trigger() != "UOWNER,UANA,UAPP" || deleters() != "UOWNER,UANA,UAPP" || strings.Contains(page, "will be able to delete") {
		t.Fatal("save dropped a configured owner", trigger(), deleters(), visible(page))
	}
	// Unticking it removes it, and it leaves the list.
	page = rulesPost(t, f, url.Values{"delete": {"on"}, "who_changed": {"1"}, "who": {"people"}, "owners": {"UANA"}})
	if trigger() != "UOWNER,UANA" || deleters() != "UOWNER,UANA" || strings.Contains(page, "UAPP") {
		t.Fatal("unticked owner kept", trigger(), deleters())
	}
}

// Live acceptance: until the probe has said whose token it is, the rule's
// only owner is "you", not another person next to "you". The dashboard and
// Rules agree, the owner is not offered as someone else, and the form still
// sends them so a save keeps them.
func TestRulesSoleOwnerIsYouBeforeTokenOwnerIsKnown(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	people := []pluginapi.Choice{{ID: "UOWNER", Label: "Owner (@owner)"}, {ID: "UANA", Label: "Ana"}}
	// The probe the fixture's first page started must not answer later.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		f.a.probeMu.Lock()
		p := f.a.probes["fixture"]
		f.a.probeMu.Unlock()
		if p != nil && p.done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first probe never finished")
		}
	}
	pending := func() {
		f.a.probeMu.Lock()
		f.a.dirs = map[string]*ruleDirectory{"fixture": {at: time.Now(), people: people}}
		f.a.probes = map[string]*probeState{"fixture": {running: true, folder: true}}
		f.a.probeMu.Unlock()
	}
	for _, path := range []string{"/", "/workflow?workspace=fixture"} {
		pending()
		page := body(t, do("GET", path, nil))
		if !strings.Contains(page, "When <strong>you</strong> react with") && !strings.Contains(page, `aria-label="Who: you"`) {
			t.Fatal(path, "sole owner not shown as you: ", visible(page))
		}
	}
	pending()
	page := body(t, do("GET", "/workflow?workspace=fixture", nil))
	if strings.Contains(page, `data-id="UOWNER"`) || strings.Contains(page, "Owner (@owner) can also delete") || !strings.Contains(page, `data-people-picker data-name="owners"`) {
		t.Fatal("owner offered as another person")
	}
	if !strings.Contains(page, `<input type="hidden" name="owners" value="UOWNER">`) {
		t.Fatal("owner not kept by the form")
	}
	running := f.a.running("fixture")
	if running == nil {
		t.Fatal("fixture not running")
	}
	dir := ruleDirectory{people: people}
	// Still unknown: the first owner is you, the rest are named.
	entry := running.Entry
	entry.Workspace.Trigger.Owners = []string{"UOWNER", "UANA"}
	two := app.Running{Entry: entry}
	if who := f.a.sentence(&two, dir, pluginapi.DeleteAccess{}).Who; who != "you and Ana" {
		t.Fatal(who)
	}
	// Known: the token's owner is you, whoever the archive owners are.
	known := pluginapi.DeleteAccess{Level: "own", Name: "@owner", Who: pluginapi.Identity{UserID: "UOWNER"}}
	if who := f.a.sentence(running, dir, known).Who; who != "you (@owner)" {
		t.Fatal(who)
	}
	entry.Workspace.Trigger.Owners = []string{"UANA"}
	two.Entry = entry
	if who := f.a.sentence(&two, dir, known).Who; who != "you and Ana" {
		t.Fatal(who)
	}
}
