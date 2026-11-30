//go:build !noslack && !windows

package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// stepsOf is the four step switches as saved: Save, thread file, mark,
// Delete.
func stepsOf(ws pluginapi.Workspace) [4]bool {
	return [4]bool{!ws.Workflow.SaveOff, ws.Workflow.SaveFile.Enabled, ws.Workflow.Notify.Enabled, deletesAny(ws)}
}

// Every step has its own switch (Save included), saved to the settings
// file and read back; changing one leaves the others as they were.
func TestWorkflowEachStepRoundTripsOnItsOwn(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	post := func(v url.Values) string {
		t.Helper()
		return body(t, do("POST", "/workflow?workspace=fixture", v))
	}
	// The page sends every switch with each change; so does this.
	form := func(s [4]bool) url.Values {
		v := url.Values{"options": {"1"}, "save": {"off"}, "delete": {"off"}}
		if s[0] {
			v.Add("save", "on")
		}
		if s[1] {
			v.Set("save_file", "on")
		}
		if s[2] {
			v.Set("notify", "on")
		}
		if s[3] {
			v.Set("delete", "on")
			v.Set("consent", "1")
		}
		return v
	}
	shown := func(page string) [4]bool {
		checked := func(name string) bool {
			return regexp.MustCompile(`type="checkbox" name="` + name + `"[^>]* checked`).MatchString(page)
		}
		return [4]bool{checked("save"), checked("save_file"), checked("notify"), strings.Contains(page, `role="switch" aria-checked="true"`)}
	}
	all := [4]bool{true, true, true, true}
	if page := post(form(all)); stepsOf(f.workspace()) != all || shown(page) != all {
		t.Fatalf("all on: saved %v, shown %v", stepsOf(f.workspace()), shown(page))
	}
	// File, mark and Delete: each off and on again, the rest untouched.
	for i, name := range []string{1: "thread file", 2: "mark", 3: "Delete"} {
		if i == 0 {
			continue
		}
		want := all
		want[i] = false
		if page := post(form(want)); stepsOf(f.workspace()) != want || shown(page) != want {
			t.Fatalf("%s off: saved %v, shown %v", name, stepsOf(f.workspace()), shown(page))
		}
		if page := post(form(all)); stepsOf(f.workspace()) != all || shown(page) != all {
			t.Fatalf("%s on again: saved %v, shown %v", name, stepsOf(f.workspace()), shown(page))
		}
	}
	// Save, with the steps that need it already off: it alone changes.
	only := [4]bool{true, false, false, false}
	post(form(only))
	none := [4]bool{}
	page := post(form(none))
	if stepsOf(f.workspace()) != none || shown(page) != none {
		t.Fatalf("Save off: saved %v, shown %v", stepsOf(f.workspace()), shown(page))
	}
	if b, _ := os.ReadFile(filepath.Join(f.home, "config.yaml")); !regexp.MustCompile(`save:\s*\{?\s*enabled: false`).Match(b) {
		t.Fatalf("Save off is not in the settings file:\n%s", b)
	}
	if page = post(form(only)); stepsOf(f.workspace()) != only || shown(page) != only || !strings.Contains(page, "Save is on. The other steps stay off until you turn them on.") {
		t.Fatalf("Save on again: saved %v, shown %v", stepsOf(f.workspace()), shown(page))
	}
}

// File, mark and Delete work from the saved copy. Turning Save off turns
// them off with it and says which; while Save is off none can be turned on,
// and each says why next to its switch.
func TestWorkflowStepsNeedSave(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	post := func(v url.Values) string {
		t.Helper()
		return body(t, do("POST", "/workflow?workspace=fixture", v))
	}
	post(url.Values{"options": {"1"}, "save_file": {"on"}, "notify": {"on"}, "marker": {"on"}})
	if stepsOf(f.workspace()) != [4]bool{true, true, true, true} {
		t.Fatalf("start: %v", stepsOf(f.workspace()))
	}
	page := body(t, do("GET", "/workflow?workspace=fixture", nil))
	for _, want := range []string{needsSaveDelete, needsSaveFile, "Turning Save off turns them off too."} {
		if !strings.Contains(page, want) {
			t.Fatalf("with Save on the page lacks %q", want)
		}
	}
	marker := f.workspace().Workflow.Delete.Marker
	// Save off, sent as the page sends it: the other switches still say on.
	page = post(url.Values{"options": {"1"}, "save": {"off"}, "save_file": {"on"}, "notify": {"on"}, "marker": {"on"}, "delete": {"on"}, "consent": {"1"}})
	ws := f.workspace()
	if stepsOf(ws) != [4]bool{} || ws.Cleanup.Enabled || ws.Workflow.Delete.Enabled {
		t.Fatalf("Save off left a step on: %v", stepsOf(ws))
	}
	if !strings.Contains(page, "Save is off, so this workflow does nothing now. Thread file, marks and Delete turned off with it: they need the saved copy.") {
		t.Fatalf("no notice: %s", visible(page))
	}
	if ws.Workflow.Delete.Marker != marker {
		t.Fatalf("the waiting emoji %q was lost", ws.Workflow.Delete.Marker)
	}
	for _, want := range []string{needsSaveDelete, needsSaveFile, needsSaveMark, "The steps below need Save on."} {
		if !strings.Contains(page, want) {
			t.Fatalf("with Save off the page lacks %q", want)
		}
	}
	for _, control := range []string{`name="save_file"`, `name="notify"`, `name="marker"`, `data-delete-switch`} {
		if !regexp.MustCompile(control + `[^>]* disabled`).MatchString(page) {
			t.Fatalf("%s can still be changed while Save is off", control)
		}
	}
	if regexp.MustCompile(`type="checkbox" name="save"[^>]* disabled`).MatchString(page) {
		t.Fatal("Save itself cannot be turned back on")
	}
	// Asked for anyway: each is refused in words, and nothing is saved.
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"delete": {"on"}, "consent": {"1"}}, needsSaveDelete},
		{url.Values{"save": {"off"}, "delete": {"on"}, "consent": {"1"}}, needsSaveDelete},
		{url.Values{"options": {"1"}, "save_file": {"on"}}, needsSaveFile},
		{url.Values{"options": {"1"}, "notify": {"on"}}, needsSaveMark},
	} {
		page = post(c.form)
		if !strings.Contains(page, c.want) || stepsOf(f.workspace()) != [4]bool{} {
			t.Fatalf("%v: steps %v, page: %s", c.form, stepsOf(f.workspace()), visible(page))
		}
	}
	// The consent for Delete is as it was: Save on, then Delete asks first.
	post(url.Values{"save": {"on"}})
	if page = post(url.Values{"delete": {"on"}}); deletesAny(f.workspace()) || !strings.Contains(page, "Confirm that marked threads will be deleted before turning delete on.") || !strings.Contains(page, "data-consent") {
		t.Fatal("Delete turned on without the consent")
	}
	if page = post(url.Values{"save": {"on"}, "delete": {"on"}, "consent": {"1"}}); !deleteOn(f.workspace()) || !strings.Contains(page, "Delete is on.") {
		t.Fatal("Delete did not turn on after the consent")
	}
}

// With every step off the sentence says so, on the Workflow page and on
// Home, and Home shows the workspace as paused.
func TestWorkflowAllStepsOffSaysNothingAndPaused(t *testing.T) {
	_, do, _ := newRulesFixture(t)
	page := body(t, do("POST", "/workflow?workspace=fixture", url.Values{"save": {"off"}}))
	got := summaryOf(t, page)
	if !strings.HasPrefix(got, "When you") || !strings.HasSuffix(got, ", ChatKeeper does nothing: every step is off.") || strings.Contains(got, "saves") || strings.Contains(got, "deletes") {
		t.Fatalf("summary %q", got)
	}
	if !strings.Contains(page, "⏸ Paused · every step is off") || strings.Contains(page, "● On") {
		t.Fatal("the Workflow page does not show it as paused")
	}
	if m := rebuiltBanned.FindString(visible(offNav(page))); m != "" {
		t.Fatalf("the page shows %q", m)
	}
	home := body(t, do("GET", "/", nil))
	if !strings.Contains(home, `<span class="status status-paused">● Paused · every step is off</span>`) || strings.Contains(home, "Working ·") {
		t.Fatalf("Home does not show it as paused: %s", visible(home))
	}
	if !strings.Contains(visible(home), "ChatKeeper does nothing: every step is off.") || strings.Contains(home, "ChatKeeper saves the whole thread") {
		t.Fatalf("Home's sentence: %s", visible(home))
	}
	if m := banned.FindString(visible(offNav(home))); m != "" {
		t.Fatalf("Home shows %q", m)
	}
	// One step on is not nothing.
	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"save": {"on"}}))
	if got = summaryOf(t, page); !strings.HasSuffix(got, ", ChatKeeper saves the whole thread to your ChatKeeper folder and leaves it in Slack.") {
		t.Fatalf("summary %q", got)
	}
	if home = body(t, do("GET", "/", nil)); strings.Contains(home, "status-paused") || !strings.Contains(home, "ChatKeeper saves the whole thread") {
		t.Fatalf("Home still paused: %s", visible(home))
	}
}

// While Save is off a reaction saves nothing; turned on again, it saves.
func TestWorkflowSaveOffSavesNothing(t *testing.T) {
	f := newBuiltinFixtureWith(t, "{mode: builtin}", func(f *builtinFixture) {
		f.trigger = "{reactions: [white_check_mark], match: any, who: owner, owners: [UOWNER]}"
	})
	send := f.session()
	csrf := csrfOf(t, send("GET", "/workflow?workspace=fixture", nil).Body.String())
	save := func(value string) {
		t.Helper()
		if w := send("POST", "/workflow?workspace=fixture", url.Values{"csrf": {csrf}, "save": {value}}); w.Code != http.StatusOK || f.workspace().Workflow.SaveOff != (value == "off") {
			t.Fatalf("save %s: %d", value, w.Code)
		}
	}
	save("off")
	f.waitConnected()
	f.react("white_check_mark", "UOWNER", true)
	time.Sleep(700 * time.Millisecond)
	if snap, _ := readSnapshot(f.a.ctx, f.workspace(), builtinKey); snap != nil {
		t.Fatal("a thread was saved while Save was off")
	}
	if n := f.posts("reactions.add", ""); n != 0 {
		t.Fatalf("ChatKeeper marked a thread %d times while every step was off", n)
	}
	// The same reaction, once Save is on again.
	save("on")
	f.waitConnected()
	f.react("white_check_mark", "UOWNER", false)
	f.react("white_check_mark", "UOWNER", true)
	f.waitArchived()
}
