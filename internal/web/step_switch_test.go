package web

import (
	"regexp"
	"strings"
	"testing"
)

// deleteSwitch is "on" or "off" as the page draws the Delete step's
// switch, or "" when the page has none.
func deleteSwitch(page string) string {
	in := regexp.MustCompile(`<input type="checkbox"[^>]* data-step="delete"[^>]*>`).FindString(page)
	switch {
	case in == "":
		return ""
	case strings.Contains(in, " checked"):
		return "on"
	}
	return "off"
}

// stepSwitch matches the one step-switch component: a label holding a
// checkbox drawn as a switch, its track and its on/off word.
var stepSwitch = regexp.MustCompile(`^<label class="step-switch"><input type="checkbox"(?: name="[a-z_]+" value="on")? role="switch" data-step="(save|file|mark|delete)" aria-label="[^"]+"(?: aria-describedby="([a-z-]+)")?( data-confirm)?( checked)?( disabled)?><span class="switch-track" aria-hidden="true"></span><span class="step-switch-word" aria-hidden="true">(on|off)</span></label>$`)

// stepHeads returns each step card's header, after its title, in order.
func stepHeads(t *testing.T, page string) map[string]string {
	t.Helper()
	heads := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<h2 id="wf-(save|file|mark|delete)">.*?</h2>(.*?)</div>`).FindAllStringSubmatch(page, -1) {
		heads[m[1]] = m[2]
	}
	if len(heads) != 4 {
		t.Fatalf("found %d step headers, want 4: %v", len(heads), heads)
	}
	return heads
}

// checkSteps asserts that every step header holds exactly the shared
// switch, saying on or off as it is checked, and that a switch with an
// explanation points at a line in the one note style.
func checkSteps(t *testing.T, page string, want map[string][2]bool) {
	t.Helper()
	for _, gone := range []string{"wf-toggle", "wf-state", `class="switch"`, "data-delete-switch", "wf-needs"} {
		if strings.Contains(page, gone) {
			t.Fatalf("the editor still has the old control %q", gone)
		}
	}
	for step, head := range stepHeads(t, page) {
		for _, name := range []string{"save", "mark", "delete"} {
			head = strings.TrimPrefix(head, `<input type="hidden" name="`+name+`" value="off">`)
		}
		m := stepSwitch.FindStringSubmatch(head)
		if m == nil {
			t.Fatalf("the %s header is not the shared step switch: %s", step, head)
		}
		on, disabled := m[4] != "", m[5] != ""
		if (m[6] == "on") != on {
			t.Fatalf("the %s switch says %q but is checked=%v", step, m[6], on)
		}
		if w, ok := want[step]; ok && (w[0] != on || w[1] != disabled) {
			t.Fatalf("%s switch: on=%v disabled=%v, want %v", step, on, disabled, w)
		}
		if (m[3] != "") != (step == "delete" && !strings.Contains(page, "data-workflow-setup")) {
			t.Fatalf("%s: only the Workflow page's Delete asks before turning on", step)
		}
		if disabled && m[2] == "" {
			t.Fatalf("the %s switch is locked without saying why", step)
		}
		if id := m[2]; id != "" && !regexp.MustCompile(`<p class="wf-note" id="`+id+`">[^<]+</p>`).MatchString(page) {
			t.Fatalf("the %s switch's explanation %q is missing or in another style", step, id)
		}
	}
}

// CheckStepSwitches is checkSteps for the setup tests (package web_test).
var CheckStepSwitches = checkSteps
