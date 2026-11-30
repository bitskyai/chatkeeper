//go:build !noslack && !windows

package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// rebuiltBanned is banned for a page the redesign rebuilt
// (docs/design/v2-non-technical.md, section 2): "workflow" and "trigger"
// are the product's own words there; the old words, ids, raw timestamps
// and permission names are still not shown.
var rebuiltBanned = regexp.MustCompile(`(?i:\b(?:cleanup|approval|source|socket mode|manifest|plugin|polling|epoch)\b)|\b[TCUBAFDGW][A-Z0-9]*[0-9][A-Z0-9]*\b|\b[0-9]{10}\.[0-9]{6}\b|\b[a-z][a-z_.]*:(?:read|write|history|join|manage)\b`)

// bannedOn is the list a page at path is held to.
func bannedOn(path string) *regexp.Regexp {
	if strings.HasPrefix(path, "/workflow") {
		return rebuiltBanned
	}
	return banned
}

// summaryOf is the page's read-only sentence, as its visible words.
func summaryOf(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<p class="rule-sentence static wf-summary" id="wf-summary">(.*?)</p>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("the page has no summary sentence")
	}
	return strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(m[1], ""))), " ")
}

// The Workflow page: one read-only sentence, then the card that starts the
// workflow and the four steps, in their fixed order.
func TestWorkflowPageIsSentenceThenStartAndSteps(t *testing.T) {
	_, do, _ := newRulesFixture(t)
	page := body(t, do("GET", "/workflow?workspace=fixture", nil))
	at := -1
	for _, want := range []string{"<h1>Workflow</h1>", `id="wf-summary"`, "Starts when", "Someone reacts with", "Save the thread", `name="save" value="on"`, "Make a thread file", "Mark it in Slack", "Delete it from Slack", "Recent"} {
		i := strings.Index(page, want)
		if i < at || i < 0 {
			t.Fatalf("%q is missing or out of order", want)
		}
		at = i
	}
	if strings.Contains(page, "draggable") || strings.Contains(page, "Add a step") {
		t.Fatal("the steps are fixed: nothing adds, removes or reorders them")
	}
	got := summaryOf(t, page)
	if !strings.HasPrefix(got, "When you") || !strings.Contains(got, " react with 🗄️ in ") || !strings.HasSuffix(got, ", ChatKeeper saves the whole thread to your ChatKeeper folder and deletes it from Slack after 1 minute.") {
		t.Fatalf("summary %q", got)
	}
}

// The sentence always says what is saved: after each change it is the
// sentence of the saved configuration, and a refused change leaves it.
func TestWorkflowSummaryEqualsSavedConfig(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	steps := url.Values{"options": {"1"}, "save_file": {"on"}, "notify": {"on"}, "marker": {"on"}}
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{steps, "saves the whole thread to your ChatKeeper folder, marks it 📥, and deletes it from Slack after 1 minute."},
		{url.Values{"minutes": {"10"}}, "marks it 📥, and deletes it from Slack after 10 minutes."},
		{url.Values{"notify_reaction": {"eyes"}}, "marks it 👀, and deletes it from Slack after 10 minutes."},
		{url.Values{"delete": {"off"}}, "marks it 👀 and leaves it in Slack."},
		{url.Values{"options": {"1"}, "save_file": {"on"}}, "saves the whole thread to your ChatKeeper folder and leaves it in Slack."},
		{url.Values{"minutes": {"7"}}, "saves the whole thread to your ChatKeeper folder and leaves it in Slack."},
	} {
		page := body(t, do("POST", "/workflow?workspace=fixture", c.form))
		got := summaryOf(t, page)
		if !strings.HasSuffix(got, c.want) {
			t.Fatalf("after %v the summary is %q, want it to end %q", c.form, got, c.want)
		}
		// What a fresh view of the saved configuration says is the same.
		// (Who "you" is by name is read again after a save; the workflow is the same.)
		named := regexp.MustCompile(`you \([^)]*\)`)
		if again := summaryOf(t, body(t, do("GET", "/workflow?workspace=fixture", nil))); named.ReplaceAllString(again, "you") != named.ReplaceAllString(got, "you") {
			t.Fatalf("the saved workflow reads %q, the page said %q", again, got)
		}
		ws := f.workspace()
		if strings.Contains(got, "deletes it") != deletesAny(ws) || strings.Contains(got, "marks it") != ws.Workflow.Notify.Enabled {
			t.Fatalf("summary %q does not match %+v", got, ws.Workflow)
		}
	}
}

// Each step's switch is saved to the settings file and read back.
func TestWorkflowStepSwitchesRoundTrip(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	post := func(v url.Values) string {
		t.Helper()
		v.Set("options", "1")
		return body(t, do("POST", "/workflow?workspace=fixture", v))
	}
	for _, c := range []struct {
		name                 string
		file, notify, marker bool
	}{{"all on", true, true, true}, {"file off", false, true, true}, {"notify off", true, false, true}, {"marker off", true, true, false}, {"all off", false, false, false}, {"all on again", true, true, true}} {
		v := url.Values{}
		for field, on := range map[string]bool{"save_file": c.file, "notify": c.notify, "marker": c.marker} {
			if on {
				v.Set(field, "on")
			}
		}
		page := post(v)
		wf := f.workspace().Workflow
		if wf.SaveFile.Enabled != c.file || wf.Notify.Enabled != c.notify || (wf.Delete.Marker != "") != c.marker {
			t.Fatalf("%s: saved %+v", c.name, wf)
		}
		for field, on := range map[string]bool{"save_file": c.file, "notify": c.notify, "marker": c.marker} {
			if regexp.MustCompile(`name="`+field+`"[^>]* checked`).MatchString(page) != on {
				t.Fatalf("%s: the page shows %s the other way", c.name, field)
			}
		}
	}
	// The file's format is one of the listed ones, and is kept.
	post(url.Values{"save_file": {"on"}, "save_format": {"text"}})
	if got := f.workspace().Workflow.SaveFile.Format; got != pluginapi.FormatText {
		t.Fatalf("format %q", got)
	}
	if page := post(url.Values{"save_file": {"on"}, "save_format": {"docx"}}); !strings.Contains(page, "Choose one of the listed file formats.") || f.workspace().Workflow.SaveFile.Format != pluginapi.FormatText {
		t.Fatal("an unlisted format was not refused")
	}
	// Delete has its own switch and asks first (off to on).
	if page := body(t, do("POST", "/workflow?workspace=fixture", url.Values{"delete": {"off"}})); deletesAny(f.workspace()) || !strings.Contains(page, `role="switch" aria-checked="false"`) {
		t.Fatal("delete did not turn off")
	}
	page := body(t, do("POST", "/workflow?workspace=fixture", url.Values{"delete": {"on"}}))
	if deletesAny(f.workspace()) || !strings.Contains(page, "Confirm that marked threads will be deleted before turning delete on.") || !strings.Contains(page, "data-consent") {
		t.Fatal("delete turned on without the consent")
	}
	if body(t, do("POST", "/workflow?workspace=fixture", url.Values{"delete": {"on"}, "consent": {"1"}})); !deleteOn(f.workspace()) {
		t.Fatal("delete did not turn on after the consent")
	}
}

// The status emoji (#94) can be changed; the three emoji must differ.
func TestWorkflowStatusEmoji(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	post := func(v url.Values) string {
		t.Helper()
		return body(t, do("POST", "/workflow?workspace=fixture", v))
	}
	post(url.Values{"options": {"1"}, "save_file": {"on"}, "notify": {"on"}, "marker": {"on"}})
	if wf := f.workspace().Workflow; wf.Notify.Reaction != "inbox_tray" || wf.Delete.Marker != "hourglass_flowing_sand" {
		t.Fatalf("a new install's marks: %+v", wf)
	}
	page := post(url.Values{"marker_reaction": {"eyes"}})
	if got := f.workspace().Workflow.Delete.Marker; got != "eyes" || !strings.Contains(page, `aria-label="Waiting emoji: :eyes:, change"`) || !strings.Contains(page, "Saved.") {
		t.Fatalf("waiting emoji %q", got)
	}
	post(url.Values{"notify_reaction": {":bookmark:"}})
	if got := f.workspace().Workflow.Notify.Reaction; got != "bookmark" {
		t.Fatalf("saved emoji %q", got)
	}
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"marker_reaction": {"file_cabinet"}}, "Choose a different emoji; this one starts the workflow."},
		{url.Values{"notify_reaction": {"file_cabinet"}}, "Choose a different emoji; this one starts the workflow."},
		{url.Values{"notify_reaction": {"eyes"}}, "Choose a different emoji; ChatKeeper already uses this one for the other mark."},
		{url.Values{"marker_reaction": {"bookmark"}}, "Choose a different emoji; ChatKeeper already uses this one for the other mark."},
		{url.Values{"reaction": {"eyes"}}, "ChatKeeper adds that emoji itself. Choose another one."},
		{url.Values{"reaction": {"bookmark"}}, "ChatKeeper adds that emoji itself. Choose another one."},
		{url.Values{"marker_reaction": {"Not An Emoji"}}, "Choose an emoji from the list."},
	} {
		page := post(c.form)
		ws := f.workspace()
		if !strings.Contains(shown(page), c.want) || ws.Workflow.Delete.Marker != "eyes" || ws.Workflow.Notify.Reaction != "bookmark" || ws.Trigger.Reactions[0] != "file_cabinet" {
			t.Fatalf("%v: want %q; saved %v %+v", c.form, c.want, ws.Trigger.Reactions, ws.Workflow)
		}
	}
	// The lists never offer an emoji another field holds.
	page = post(url.Values{})
	for field, taken := range map[string][]string{"reaction": {"eyes", "bookmark"}, "notify_reaction": {"file_cabinet", "eyes"}, "marker_reaction": {"file_cabinet", "bookmark"}} {
		for _, name := range taken {
			if strings.Contains(page, `name="`+field+`" value="`+name+`"`) {
				t.Errorf("%s offers %s, which another field holds", field, name)
			}
		}
	}
	// Changing only a status emoji is not a change of who or what deletes:
	// the delete owners and the emoji that starts the workflow are untouched.
	if ws := f.workspace(); strings.Join(ws.CleanupApproval().Owners, ",") != "UOWNER" || strings.Join(ws.CleanupApproval().Reactions, ",") != "file_cabinet" {
		t.Fatalf("status emoji changed the delete rule: %+v", ws.CleanupApproval())
	}
}

// The chosen status emoji are the ones the next run puts on the thread.
func TestWorkflowStatusEmojiUsedOnNextRun(t *testing.T) {
	f := newBuiltinFixtureWith(t, simpleWorkflow, func(f *builtinFixture) {
		f.trigger = "{reactions: [white_check_mark], match: any, who: owner, owners: [UOWNER]}"
		f.cleanup = "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, scope: thread, min_age_hours: 0, allow_zero_age: true, approval: {who: owner, owners: [UOWNER], reactions: [white_check_mark]}}"
		ownerToken(t, f)
	})
	send := f.session()
	csrf := csrfOf(t, send("GET", "/workflow?workspace=fixture", nil).Body.String())
	for _, v := range []url.Values{{"options": {"1"}, "save_file": {"on"}, "notify": {"on"}, "marker": {"on"}}, {"notify_reaction": {"bookmark"}, "marker_reaction": {"eyes"}}} {
		v.Set("csrf", csrf)
		if w := send("POST", "/workflow?workspace=fixture", v); w.Code != http.StatusOK {
			t.Fatal(w.Code)
		}
	}
	if wf := f.workspace().Workflow; wf.Notify.Reaction != "bookmark" || wf.Delete.Marker != "eyes" {
		t.Fatalf("saved %+v", wf)
	}
	f.waitConnected()
	f.waitArmed()
	f.react("white_check_mark", "UOWNER", true)
	f.waitRun("notified and waiting to delete", func(r *runState) bool {
		return stepIs(stepNotify, statusDone)(r) && stepIs(stepDelete, statusScheduled)(r) && r.Steps[stepDelete].Marked
	})
	if f.posts("reactions.add", "bookmark") != 1 || f.posts("reactions.add", "eyes") != 1 {
		t.Fatalf("the run added bookmark %d and eyes %d times", f.posts("reactions.add", "bookmark"), f.posts("reactions.add", "eyes"))
	}
	if f.posts("reactions.add", "inbox_tray")+f.posts("reactions.add", "hourglass_flowing_sand") != 0 {
		t.Fatal("the run still used the emoji of a new install")
	}
}

// The page asking for its Recent list again reads only that: no people,
// channels or emoji are fetched for it.
func TestWorkflowRecentPollReadsNothingElse(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	// Nothing kept, here or in the stored copy: the next read asks again.
	f.a.forgetDirectory("fixture")
	lists := func() int {
		return f.fake.Calls("users.list") + f.fake.Calls("conversations.list") + f.fake.Calls("users.conversations") + f.fake.Calls("emoji.list")
	}
	before := lists()
	send("GET", "/workflow?workspace=fixture", nil)
	full := lists() - before
	if full == 0 {
		t.Fatal("a page view read no lists, so the poll proves nothing")
	}
	// Nothing kept, here or in the stored copy: the next read asks again.
	f.a.forgetDirectory("fixture")
	before = lists()
	login := httptest.NewRecorder()
	f.a.ServeHTTP(login, httptest.NewRequest("GET", "http://127.0.0.1/login?token=synthetic-launch", nil))
	cookie := login.Result().Cookies()[0]
	for range 5 {
		req := httptest.NewRequest("GET", "http://127.0.0.1/workflow?workspace=fixture", nil)
		req.Header.Set("HX-Request", "true")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, req)
		if r := w.Body.String(); !strings.Contains(r, `id="rules-recent"`) {
			t.Fatal("the answer has no Recent list")
		}
	}
	if n := lists() - before; n != 0 {
		t.Fatalf("five polls read %d lists (one page view read %d)", n, full)
	}
}
