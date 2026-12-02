//go:build !noslack

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/chromedp/chromedp"
)

// The card's own page is rebuilt: it is held to the redesign's word list.
func init() { rebuiltPages["/settings/builder"] = true; rebuiltPages["/settings/integrations"] = true }

// tasksBuilder registers T21 (the automation steps card): "Use ChatKeeper
// inside a Slack workflow", from the card, through the update panel, to a
// first step run and the card showing Ready. It needs a paid workspace and
// the App-Level Token.
//
// Live, a step can only run from a workflow somebody published in Slack.
// Publish one that starts on an emoji reaction in CK_CHANNEL and has a
// ChatKeeper step, and name its emoji in CK_WORKFLOW_REACTION: the task
// reacts with it and waits for the run. Leave that step's Message link
// empty: the run then ends with the message-link sentence, which the card
// must repeat, and ChatKeeper sends nobody a confirmation message (the
// harness refuses any message outside CK_CHANNEL). Without the workflow the
// task is incomplete, never a pass.
func (h *harness) tasksBuilder() {
	ready := h.fixture("T21-paid", func() error {
		if h.fake == nil {
			if h.process == nil {
				return h.start()
			}
			return nil
		}
		// The synthetic workspace is on a paid plan from here on. The app
		// is restarted without its kept copy of the workspace (the plan is
		// kept for six hours, see T10) so that it reads the plan again.
		h.stop()
		if e := os.Remove(filepath.Join(h.home, "state", "snapshots.json")); e != nil && !os.IsNotExist(e) {
			return errors.New("could not remove what was kept about the workspace")
		}
		h.fake.Overrides["team.billing.info"] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"plan":"std"}`))
		}
		if e := h.start(); e != nil {
			return errors.New("restart failed")
		}
		return nil
	})
	h.task("T21", func() (string, error) {
		started := time.Now()
		if !ready {
			return "", errors.New("blocked by failed T21 fixture")
		}
		settings := func() error { return chromedp.Do(h.ctx, chromedp.Navigate(h.base+"/settings/")) }
		// The card says where the workspace stands; the plan and the live
		// connection are read moments after the app starts.
		state := ""
		for deadline := time.Now().Add(30 * time.Second); ; {
			if e := settings(); e != nil {
				return "", e
			}
			text := h.text()
			if !strings.Contains(text, "Workflow Builder") {
				return h.unavailable("Workflow Builder card on Settings")
			}
			for _, s := range []string{"Add the steps", "Almost ready", "● Ready", "Not available", "Needs the App-Level Token", "Not connected", "Not known yet"} {
				if strings.Contains(text, s) {
					state = s
					break
				}
			}
			if state == "Add the steps" || state == "Almost ready" || state == "● Ready" || time.Now().After(deadline) {
				break
			}
			if e := h.pause(time.Second); e != nil {
				return "", e
			}
		}
		switch state {
		case "Not available":
			if h.fake == nil && strings.Contains(h.text(), "need a paid Slack plan") {
				return missing + ": this workspace is on the Free plan, and the card says so; T21 runs on the paid workspace", nil
			}
			return "", errors.New("the card says Not available on a paid workspace")
		case "Needs the App-Level Token", "Not connected":
			if h.fake == nil && h.appToken == "" {
				return missing + ": the card asks for the App-Level Token; set CK_APP_TOKEN", nil
			}
			return "", errors.New("the card says: " + state)
		case "":
			return "", errors.New("the card shows no state")
		case "Not known yet":
			return "", errors.New("the card never learned the plan")
		}
		if strings.Contains(h.text(), "● Ready") && state != "● Ready" {
			return "", errors.New("the card says Ready before any step ran")
		}
		if state == "Add the steps" {
			if !strings.Contains(h.text(), "doesn't have ChatKeeper's steps yet") && !strings.Contains(h.text(), "changed its steps") {
				return "", errors.New("the card does not say why the steps are missing")
			}
			if e := h.settingsClick("link", "Update the app in Slack"); e != nil {
				return "", e
			}
			text := h.text()
			for _, want := range []string{"Update the ChatKeeper app", "Open App Manifest", "function_executed", "function_runtime: remote", "org_deploy_enabled: true", "functions:", "Save Changes", "Open Install App"} {
				if !strings.Contains(text, want) {
					return "", fmt.Errorf("the panel lacks %q", want)
				}
			}
			for _, never := range []string{"one click", "tokens stay the same"} {
				if strings.Contains(strings.ToLower(text), never) {
					return "", fmt.Errorf("the panel promises %q", never)
				}
			}
			if h.has("button", "Check again") {
				return "", errors.New("the panel offers to check what ChatKeeper cannot see")
			}
			if h.fake == nil {
				return missing + ": needs a person to add the lines in Slack and reinstall; then run T21 again", nil
			}
			// The fake Slack app pages: the person adds the lines, saves
			// and reinstalls, and says so.
			if e := h.settingsClick("button", "I saved the changes and reinstalled"); e != nil {
				return "", e
			}
		} else if e := h.settingsClick("link", "Workflow Builder"); e != nil {
			return "", e
		}
		if state != "● Ready" {
			if e := h.waitText("Almost ready", 10*time.Second); e != nil {
				return "", e
			}
			if !h.has("switch", "Run workflow steps") || !h.has("link", "Open Workflow Builder") || !h.has("link", "How to add a step") {
				return "", errors.New("the card lacks the switch, the way into Workflow Builder or the pictures")
			}
			if strings.Contains(h.text(), "● Ready") {
				return "", errors.New("the card says Ready before any step ran")
			}
		}
		// A first step run. In Slack it is the person's workflow that runs
		// it; ChatKeeper only hears that it did.
		noLink := false
		switch {
		case h.fake != nil:
			for deadline := time.Now().Add(20 * time.Second); !h.fake.Connected() && time.Now().Before(deadline); {
				if e := h.pause(250 * time.Millisecond); e != nil {
					return "", e
				}
			}
			if !h.fake.Connected() {
				return "", errors.New("the app has no live connection")
			}
			// The step was added without its message link: the commonest
			// first mistake. It is a run all the same.
			noLink = true
			h.fake.Emit("TFIXTURE", map[string]any{"type": "function_executed", "function": map[string]any{"callback_id": pluginapi.ActionArchiveThread}, "inputs": map[string]any{"user_id": "UOWNER"}, "function_execution_id": "FxT21", "workflow_execution_id": "WxT21", "bot_access_token": "xwfp-synthetic"})
		case os.Getenv("CK_WORKFLOW_REACTION") != "":
			ref, e := h.thread()
			if e != nil {
				return "", e
			}
			if _, e = h.api(h.user, "reactions.add", map[string]string{"channel": h.channel, "timestamp": ref[0].TS, "name": os.Getenv("CK_WORKFLOW_REACTION")}); e != nil {
				return "", e
			}
		default:
			return missing + ": publish a workflow with a ChatKeeper step and set CK_WORKFLOW_REACTION so the task can run it", nil
		}
		shown := false
		for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); {
			if e := settings(); e != nil {
				return "", e
			}
			if shown = strings.Contains(h.text(), "● Ready") && h.builderRunAfter(started); shown {
				break
			}
			if e := h.pause(2 * time.Second); e != nil {
				return "", e
			}
		}
		if !shown {
			return "", errors.New("a step ran and the card does not say Ready")
		}
		text := h.text()
		for _, want := range []string{"Use ChatKeeper as steps inside your own Slack workflows.", "Steps you can add in Slack:", "Archive thread"} {
			if !strings.Contains(text, want) {
				return "", fmt.Errorf("the Ready card lacks %q", want)
			}
		}
		if !h.has("switch", "Run workflow steps") {
			return "", errors.New("the Ready card has no switch")
		}
		detail := "from the card, through the update panel, to a first step run; the card says Ready"
		if noLink {
			const says = "Last run failed: the step has no message link. In Slack, edit the step → Message link → {} Insert a variable → Link to the message that was reacted to."
			if !strings.Contains(text, says) {
				return "", errors.New("the card does not say what the failed run needs")
			}
			detail += ", and what the run without a message link needs"
		}
		return detail, h.snapshot("ready")
	})
	// The pictures in README and docs come from this synthetic workspace,
	// so they show no real name or id (CK_DOCS_SCREENSHOTS names the folder).
	if dir := os.Getenv("CK_DOCS_SCREENSHOTS"); dir != "" && h.fake != nil {
		h.fixture("docs-screenshots", func() error { return h.docShots(dir) })
	}
}

// docShots saves one picture per page under stable names.
func (h *harness) docShots(dir string) error {
	if e := os.MkdirAll(dir, 0755); e != nil {
		return e
	}
	shot := func(name, path string) error {
		if path != "" {
			if e := chromedp.Do(h.ctx, chromedp.Navigate(h.base+path)); e != nil {
				return e
			}
		}
		if e := h.pause(700 * time.Millisecond); e != nil {
			return e
		}
		// Token fields never show their contents in a picture.
		var unused string
		_ = h.eval(`(()=>{for(const e of document.querySelectorAll('input,textarea'))e.style.webkitTextSecurity='disc';return ''})()`, &unused)
		var b []byte
		ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
		defer cancel()
		if e := chromedp.Do(ctx, capture(&b, chromedp.CaptureScreenshot())); e != nil {
			return fmt.Errorf("picture %s failed", name)
		}
		return os.WriteFile(filepath.Join(dir, name+".png"), b, 0644)
	}
	if e := chromedp.Do(h.ctx, chromedp.Navigate(h.base+"/settings/")); e != nil {
		return e
	}
	var id string
	if e := h.eval(`(document.querySelector('.settings-workspace')?.id||'').replace(/^workspace-/,'')`, &id); e != nil || id == "" {
		return errors.New("no workspace on Settings")
	}
	// A run whose message link is in order, so the Ready card has no warning
	// on it. It names a message that is gone: the step ends there, before it
	// would send anybody a confirmation.
	h.fake.Emit("TFIXTURE", map[string]any{"type": "function_executed", "function": map[string]any{"callback_id": pluginapi.ActionArchiveThread}, "inputs": map[string]any{"user_id": "UOWNER", "message_link": "https://fixture.slack.com/archives/" + h.channel + "/p1000000000000001"}, "function_execution_id": "FxDocs", "workflow_execution_id": "WxDocs", "bot_access_token": "xwfp-synthetic"})
	// Something recent on Home.
	if ref, e := h.thread(); e == nil && len(ref) > 0 {
		_ = h.react(h.user, ref[0].TS, true)
		_ = h.homePage()
		_ = h.waitRow(ref, "Saved", 150*time.Second)
	}
	q := "?workspace=" + id
	for _, p := range [][2]string{
		{"home", "/"},
		{"workflow", "/workflow" + q},
		{"saved-threads", "/threads"},
		{"activity", "/activity"},
		{"settings", "/settings/"},
		{"builder-ready", "/settings/builder" + q},
	} {
		if e := shot(p[0], p[1]); e != nil {
			return e
		}
	}
	// One saved thread, opened from the list.
	if e := chromedp.Do(h.ctx, chromedp.Navigate(h.base+"/threads")); e != nil {
		return e
	}
	var opened string
	_ = h.eval(`(()=>{const a=[...document.querySelectorAll('main a')].find(a=>{const h=a.getAttribute('href')||'';return h.startsWith('/threads')&&h.length>'/threads'.length&&!/[?&]q=/.test(h)&&a.getClientRects().length});if(!a)return '';a.click();return 'ok'})()`, &opened)
	if opened == "ok" {
		if e := shot("saved-thread", ""); e != nil {
			return e
		}
	}
	// The first two setup screens, on a fresh home.
	original := h.home
	h.stop()
	home, e := os.MkdirTemp("", "chatkeeper-usability-docs-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(home)
	h.home = home
	defer func() { h.stop(); h.home = original }()
	if e = h.start(); e != nil {
		return e
	}
	if h.has("button", "Connect Slack") {
		if e = h.click("button", "Connect Slack"); e != nil {
			return e
		}
	}
	if !h.has("textbox", "Paste the tokens") {
		return errors.New("token fields missing")
	}
	for _, token := range []string{h.bot, h.user} {
		if e = h.paste("Paste the tokens", token); e != nil {
			return e
		}
	}
	if e = shot("setup-connect", ""); e != nil {
		return e
	}
	if e = h.waitEnabled("button", "Continue", 15*time.Second); e != nil {
		return e
	}
	if e = h.click("button", "Continue"); e != nil {
		return e
	}
	return shot("setup-workflow", "")
}

// waitEnabled waits until exactly one such control is there and can be
// clicked, as a person would before clicking it.
func (h *harness) waitEnabled(role, label string, d time.Duration) error {
	for deadline := time.Now().Add(d); ; {
		var v string
		if e := h.eval(fmt.Sprintf(`(()=>{%s const es=find(%q,%q);return String(es.length===1&&!es[0].disabled)})()`, semantics, role, label), &v); e == nil && v == "true" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s %s stayed unavailable", role, label)
		}
		if e := h.pause(100 * time.Millisecond); e != nil {
			return e
		}
	}
}

// The socket receipt time proves a new function_executed; Ready can be old.
func (h *harness) builderRunAfter(marker time.Time) bool {
	b, err := os.ReadFile(filepath.Join(h.home, "state", "snapshots.json"))
	if err != nil {
		return false
	}
	var cache struct{ Records []pluginapi.FactRecord }
	if json.Unmarshal(b, &cache) != nil {
		return false
	}
	for _, r := range cache.Records {
		if !strings.HasPrefix(r.Workspace, "~steps:") {
			continue
		}
		var run struct {
			RanAt time.Time `json:"ran_at"`
		}
		if json.Unmarshal(r.Data, &run) == nil && run.RanAt.After(marker) {
			return true
		}
	}
	return false
}
