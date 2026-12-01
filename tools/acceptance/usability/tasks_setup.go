//go:build !noslack

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
)

// The setup screens are rebuilt: Connect, and Your workflow with the
// Workflow page's editor. They share one address with Try it, so all three
// are held to the redesign's words: "what works here" on Connect names
// Workflow Builder, and the second screen is about the workflow.
func init() { rebuiltPages["/setup"] = true }

// planScope lets the app read the workspace's plan.
const planScope = "team.billing:read"

// tasksSetup registers T16 and T22 (the Connect screen and the update-the-app panel).
func (h *harness) tasksSetup() {
	// A fresh home: both tasks happen on the first screen of a new install.
	originalHome := h.home
	h.stop()
	h.instant = false
	home, e := os.MkdirTemp("", "chatkeeper-usability-connect-")
	if e == nil {
		defer os.RemoveAll(home)
		h.home = home
		defer func() { h.stop(); h.home = originalHome }()
		e = h.start()
	}
	ready := e == nil && h.fixture("connect-first-token", func() error {
		if h.has("button", "Connect Slack") {
			if e := h.click("button", "Connect Slack"); e != nil {
				return e
			}
		}
		if !h.has("textbox", "Paste the tokens") {
			return errors.New("token fields missing")
		}
		return h.paste("Paste the tokens", h.bot)
	})
	h.task("T16", func() (string, error) {
		if !ready {
			return h.unavailable("Connect screen with a first token")
		}
		if v := rebuiltViolations(h.text()); len(v) > 0 {
			return "", fmt.Errorf("the Connect screen says %s", strings.Join(v, ", "))
		}
		// "Where do I get the third token?" The third field is the
		// App-Level Token; its link must open that token's page of this app.
		const label = "Where is the App-Level Token?"
		if !h.has("link", label) {
			return h.unavailable("a link to where the third token is")
		}
		var href string
		if e := h.eval(fmt.Sprintf(`(()=>{%s const a=find('link',%q)[0];a.addEventListener('click',e=>e.preventDefault(),{once:true});return a.href})()`, semantics, label), &href); e != nil {
			return "", errors.New("link inspection failed")
		}
		if !strings.HasPrefix(href, "https://app.slack.com/app-settings/T") || !strings.HasSuffix(href, "/general") {
			return "", errors.New("the link does not open this app's Basic Information page")
		}
		if h.fake != nil && href != "https://app.slack.com/app-settings/TFIXTURE/AFIXTURE/general" {
			return "", errors.New("the link names another app")
		}
		if e := h.click("link", label); e != nil {
			return "", e
		}
		if h.current.Clicks != 1 {
			return "", errors.New("requires one click")
		}
		return "one click opens Basic Information of this app, where App-Level Tokens are", nil
	})
	h.task("T22", func() (string, error) {
		if !ready {
			return h.unavailable("Connect screen with a first token")
		}
		// ChatKeeper asks for the plan permission only once its own app
		// does. Until live gate G1 of the design has passed, the manifest
		// leaves it out (the fallback in §4.5): no workspace is told its
		// plan is hidden, so there is nothing to fix yet. Once the scope
		// is in the manifest, the task is asserted below.
		asks := strings.Contains(slack.AppManifest, "- "+planScope+"\n")
		// "ChatKeeper says it can't see your Slack plan. Fix it."
		const says = "can't see your Slack plan"
		_ = h.waitText(says, 5*time.Second)
		shown := strings.Contains(h.text(), says)
		if !asks {
			if shown {
				return "", errors.New("the plan is said to be hidden, but ChatKeeper's app does not ask to read it")
			}
			return deferredPrefix + "live gate G1 not run; §4.5 fallback in effect", nil
		}
		if h.fake == nil {
			return missing + ": needs a person to edit the app in Slack", nil
		}
		if !shown {
			return "", errors.New("ChatKeeper's app asks to read the plan, but the screen does not say it can't see it")
		}
		if e := h.click("button", says); e != nil {
			return "", e
		}
		text := h.text()
		for _, want := range []string{"Update the ChatKeeper app", "Open App Manifest", "- " + planScope, "Save Changes", "Open Install App", "Check again"} {
			if !strings.Contains(text, want) {
				return "", fmt.Errorf("the panel lacks %q", want)
			}
		}
		if strings.Count(text, "\n+") > 1 && strings.Count(text, "- "+planScope) != 1 {
			return "", errors.New("the panel lists more than the one missing line")
		}
		for _, never := range []string{"one click", "tokens stay the same"} {
			if strings.Contains(strings.ToLower(text), never) {
				return "", fmt.Errorf("the panel promises %q", never)
			}
		}
		// Too early: nothing was changed in Slack yet.
		if e := h.click("button", "Check again"); e != nil {
			return "", e
		}
		if e := h.waitText("still doesn't list it", 10*time.Second); e != nil {
			return "", e
		}
		// The fake Slack app pages: the person adds the line, saves and
		// reinstalls. From then on Slack lists the permission.
		restore := h.grantScope(planScope)
		defer restore()
		if e := h.click("button", "Check again"); e != nil {
			return "", e
		}
		// The screen already shows other ticks, so wait for the answer:
		// the warning goes away.
		for deadline := time.Now().Add(10 * time.Second); strings.Contains(h.text(), says); {
			if time.Now().After(deadline) {
				return "", errors.New("the plan is still said to be hidden")
			}
			if e := h.pause(250 * time.Millisecond); e != nil {
				return "", e
			}
		}
		if e := h.waitText("✓ ", 10*time.Second); e != nil {
			return "", e
		}
		return "the panel names the one line to add; Check again confirms it", nil
	})
}

// grantScope makes the fake Slack list one more permission for every token,
// as it does after the app was changed and reinstalled.
func (h *harness) grantScope(scope string) (restore func()) {
	old := h.fake.Overrides["auth.test"]
	h.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		old(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Set("X-OAuth-Scopes", rec.Header().Get("X-OAuth-Scopes")+","+scope)
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}
	return func() { h.fake.Overrides["auth.test"] = old }
}
