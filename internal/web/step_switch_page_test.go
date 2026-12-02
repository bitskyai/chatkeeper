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
