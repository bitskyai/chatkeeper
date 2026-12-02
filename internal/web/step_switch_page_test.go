//go:build !noslack && !windows

package web

import (
	"net/url"
	"strings"
	"testing"
)

// Every step header on the Workflow page uses the same switch: on, then
// with Save off (the other three off and locked, each saying why).
func TestWorkflowStepsShareOneSwitch(t *testing.T) {
	_, do, _ := newRulesFixture(t)
	page := body(t, do("GET", "/workflow?workspace=fixture", nil))
	checkSteps(t, page, map[string][2]bool{"save": {true, false}, "file": {true, false}, "delete": {true, false}})

	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"options": {"1"}, "save": {"off"}}))
	checkSteps(t, page, map[string][2]bool{"save": {false, false}, "file": {false, true}, "mark": {false, true}, "delete": {false, true}})
	// The off lines are in the note style, never body text of their own.
	for _, off := range []string{"Off: reacting saves nothing, so this workflow does nothing.", "Off: nothing is saved, so nothing is deleted."} {
		if !strings.Contains(page, `<p class="wf-note">`+off+`</p>`) {
			t.Fatalf("%q is not in the note style", off)
		}
	}

	// Save on again: the others stay off until turned on; Mark follows its two marks.
	checkSteps(t, body(t, do("POST", "/workflow?workspace=fixture", url.Values{"save": {"off", "on"}})), map[string][2]bool{"save": {true, false}, "mark": {false, false}, "delete": {false, false}})
	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"options": {"1"}, "save": {"off", "on"}, "marker": {"on"}}))
	checkSteps(t, page, map[string][2]bool{"save": {true, false}, "mark": {true, false}, "delete": {false, false}})
	if !strings.Contains(page, `<p class="wf-note">Off: a saved thread stays in Slack.</p>`) {
		t.Fatal("Delete off is not in the note style")
	}
	page = body(t, do("POST", "/workflow?workspace=fixture", url.Values{"options": {"1"}, "save": {"off", "on"}}))
	checkSteps(t, page, map[string][2]bool{"mark": {false, false}})
}

// Without JavaScript the Mark and Delete switches post like Save: a hidden
// "off" then the switch's "on". Mark off turns both marks off; Delete on
// still needs the person's consent.
func TestWorkflowSwitchesPostWithoutJavaScript(t *testing.T) {
	_, do, _ := newRulesFixture(t)
	page := body(t, do("GET", "/workflow?workspace=fixture", nil))
	for _, want := range []string{`<input type="hidden" name="mark" value="off">`, `<input type="hidden" name="delete" value="off">`, `name="mark" value="on"`, `name="delete" value="on"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("page has no %s", want)
		}
	}
	base := func(extra url.Values) url.Values {
		v := url.Values{"options": {"1"}, "save": {"off", "on"}, "save_file": {"on"}}
		for k, x := range extra {
			v[k] = x
		}
		return v
	}
	// Both marks ticked, Mark on: both stay on.
	page = body(t, do("POST", "/workflow?workspace=fixture", base(url.Values{"mark": {"off", "on"}, "notify": {"on"}, "marker": {"on"}})))
	checkSteps(t, page, map[string][2]bool{"mark": {true, false}})
	// Mark posted off with the boxes still ticked: both marks off.
	page = body(t, do("POST", "/workflow?workspace=fixture", base(url.Values{"mark": {"off"}, "notify": {"on"}, "marker": {"on"}})))
	checkSteps(t, page, map[string][2]bool{"mark": {false, false}})
	// The hidden off alone turns Delete off; on again without consent is refused.
	checkSteps(t, body(t, do("POST", "/workflow?workspace=fixture", base(url.Values{"delete": {"off"}}))), map[string][2]bool{"delete": {false, false}})
	page = body(t, do("POST", "/workflow?workspace=fixture", base(url.Values{"delete": {"off", "on"}})))
	if !strings.Contains(page, "Confirm that marked threads will be deleted") {
		t.Fatalf("Delete turned on without consent: %s", page)
	}
}
