//go:build !noslack

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/chromedp/chromedp"
)

// fakeBot is the app the synthetic workspace has besides its two people.
const fakeBot = "UFIXTUREDEPLOY"

// tasksPickers registers T13 and T14 (the emoji and people pickers).
// Pages this area rebuilt are added to rebuiltPages in an init here.
func (h *harness) tasksPickers() {
	if h.fake != nil {
		// The synthetic workspace gains one bot, Deploy Bot, and ChatKeeper's
		// own bot (UBOT, as auth.test answers for the bot token), renamed:
		// it must never be offered, whatever it is called.
		h.fake.Overrides["users.list"] = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "members": []any{
				map[string]any{"id": "UOWNER", "name": "Fixture owner", "is_admin": true},
				map[string]any{"id": "UMEMBER", "name": "Fixture member", "is_admin": false},
				map[string]any{"id": fakeBot, "name": "deploy_bot", "real_name": "Deploy Bot", "is_bot": true},
				map[string]any{"id": "UBOT", "name": "archive_helper", "real_name": "Archive Helper", "is_bot": true},
			}})
		}
	}
	// The scenarios before this area leave the app stopped; run it again
	// on the first install's home, and leave things as they were found.
	if h.process == nil {
		if e := h.start(); e != nil {
			for _, id := range []string{"T13", "T14"} {
				h.task(id, func() (string, error) { return "", fmt.Errorf("cannot start the app: %w", e) })
			}
			return
		}
		defer h.stop()
	}
	var trigger, original []string
	if ws, e := h.savedWorkspace(); e == nil {
		original = ws.Trigger.Reactions
	}
	h.task("T13", func() (string, error) {
		if e := h.workflowPage(); e != nil {
			return "", e
		}
		// Fixture: the stored list is read again so that it holds the bot,
		// and the page is loaded again to show it. Neither is a click.
		if e := h.refreshList("people"); e != nil {
			return "", e
		}
		if e := chromedp.Do(h.ctx, chromedp.Reload()); e != nil {
			return "", errors.New("could not load the page again")
		}
		// The picker is under Who (design 2.3); opening Who is one of
		// the task's clicks.
		if !h.has("button", "Choose people or apps") && h.has("button", "Who") {
			if e := h.click("button", "Who"); e != nil {
				return "", e
			}
		}
		if !h.has("button", "Choose people or apps") {
			return h.unavailable("people and apps picker")
		}
		for _, step := range [][2]string{{"button", "Choose people or apps"}, {"tab", "Apps & bots"}} {
			if e := h.click(step[0], step[1]); e != nil {
				return "", e
			}
		}
		if h.has("checkbox", "Archive Helper") {
			return "", errors.New("ChatKeeper's own bot is offered")
		}
		if !h.has("checkbox", "Deploy Bot") {
			return "", errors.New("no bot named Deploy Bot under Apps & bots")
		}
		if e := h.click("checkbox", "Deploy Bot"); e != nil {
			return "", e
		}
		if e := h.waitText("Deploy Bot will be able to save and delete threads by reacting", 3*time.Second); e != nil {
			return "", errors.New("the consequence of choosing a bot is not stated")
		}
		// The page asks to confirm a new deleter as soon as one is ticked,
		// beside the open list; a person answers it there. Only a page
		// that does not ask yet needs the list closed first.
		if h.waitFor("button", "Continue", 3*time.Second) != nil {
			if e := h.click("button", "Done"); e != nil {
				return "", e
			}
		}
		if e := h.saveWorkflow(func(ws pluginapi.Workspace) bool {
			return h.fake == nil || slices.Contains(ws.CleanupApproval().Owners, fakeBot)
		}); e != nil {
			return "", errors.New("the saved workflow does not let Deploy Bot delete")
		}
		if h.current.Clicks > 6 {
			return "", fmt.Errorf("%d clicks, at most 6", h.current.Clicks)
		}
		ws, e := h.savedWorkspace()
		if e != nil {
			return "", e
		}
		trigger = ws.Trigger.Reactions
		return "Deploy Bot chosen under Apps & bots; the page says it can save and delete", nil
	})
	h.task("T14", func() (string, error) {
		if e := h.workflowPage(); e != nil {
			return "", e
		}
		if len(trigger) == 0 {
			ws, e := h.savedWorkspace()
			if e != nil {
				return "", e
			}
			trigger = ws.Trigger.Reactions
		}
		if len(trigger) == 0 || !h.has("button", ":"+trigger[0]+":") {
			return h.unavailable("emoji picker for the trigger")
		}
		if e := h.click("button", ":"+trigger[0]+":"); e != nil {
			return "", e
		}
		if e := h.typeInto("Search all emoji", "recycling"); e != nil {
			return "", e
		}
		var scrolled string
		_ = h.eval(`String([...document.querySelectorAll('[role=dialog]')].some(d=>[...d.querySelectorAll('*')].some(e=>e.scrollTop>0)))`, &scrolled)
		if scrolled == "true" {
			return "", errors.New("the result needed scrolling")
		}
		if e := h.click("button", "recycle"); e != nil {
			return "", e
		}
		if e := h.saveWorkflow(func(ws pluginapi.Workspace) bool { return slices.Contains(ws.Trigger.Reactions, "recycle") }); e != nil {
			ws, _ := h.savedWorkspace()
			return "", fmt.Errorf("trigger is %v", ws.Trigger.Reactions)
		}
		return "trigger changed to ♻️ by searching, without scrolling", nil
	})
	// Later scenarios mark threads with the emoji a new install uses, as the
	// owner alone: both tasks leave the workflow as they found it.
	if len(original) > 0 && original[0] != "recycle" {
		h.fixture("restore-trigger", func() error {
			if e := h.workflowPage(); e != nil {
				return e
			}
			ws, e := h.savedWorkspace()
			if e != nil || len(ws.Trigger.Reactions) == 0 {
				return errors.New("cannot read the saved workflow")
			}
			if ws.Trigger.Reactions[0] == original[0] {
				return nil
			}
			if e := h.click("button", ":"+ws.Trigger.Reactions[0]+":"); e != nil {
				return e
			}
			words := strings.ReplaceAll(original[0], "_", " ")
			if e := h.typeInto("Search all emoji", words); e != nil {
				return e
			}
			if e := h.waitFor("button", words, 5*time.Second); e != nil {
				return e
			}
			if e := h.click("button", words); e != nil {
				return e
			}
			return h.saveWorkflow(func(ws pluginapi.Workspace) bool { return slices.Contains(ws.Trigger.Reactions, original[0]) })
		})
	}
	h.fixture("restore-who", h.ownerOnly)
}

// workflowPage opens the Workflow page from the navigation.
func (h *harness) workflowPage() error {
	if e := h.homePage(); e != nil {
		return e
	}
	if !h.has("link", "Workflow") {
		return h.uiMissing("Workflow link")
	}
	return h.click("link", "Workflow")
}

// saveWorkflow waits until the change just made is what is saved. The
// Workflow page saves each change as it is made (design 2.3); a page with a
// Save changes button is saved with it. A new deleter is saved only once the
// confirmation the page asks for is accepted.
func (h *harness) saveWorkflow(saved func(pluginapi.Workspace) bool) error {
	if h.has("button", "Save changes") {
		if e := h.click("button", "Save changes"); e != nil {
			return e
		}
	}
	confirmed := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if ws, e := h.savedWorkspace(); e == nil && saved(ws) {
			return nil
		}
		for _, label := range []string{"Allow them to delete", "Yes, allow", "Confirm", "Continue"} {
			if !confirmed && h.has("button", label) {
				if e := h.click("button", label); e != nil {
					return e
				}
				confirmed = true
				break
			}
		}
		if e := h.pause(100 * time.Millisecond); e != nil {
			return e
		}
	}
	return errors.New("the change was not saved")
}

// typeInto types text into a visible text box, counting the characters.
func (h *harness) typeInto(label, text string) error {
	var ok string
	e := h.eval(fmt.Sprintf(`(()=>{%s const es=find('textbox',%q);if(es.length!==1)return 'unavailable';const e=es[0];e.focus();e.value=%q;e.dispatchEvent(new InputEvent('input',{bubbles:true,inputType:'insertText',data:%q}));return 'ok'})()`, semantics, label, text, text), &ok)
	if e != nil || ok != "ok" {
		return fmt.Errorf("no text box %s", label)
	}
	h.current.Typed += len([]rune(text))
	return h.snapshot("type")
}

// refreshList asks for a new read of one kind, as "Refresh list" does, so
// the fake workspace's bot is listed. It is a fixture step: no click counts.
func (h *harness) refreshList(kind string) error {
	if h.fake == nil {
		return nil
	}
	var ok string
	js := fmt.Sprintf(`(async()=>{const p=document.querySelector('[data-people-picker]');const csrf=document.querySelector('input[name=csrf]');if(!p||!csrf)return 'missing';const r=await fetch('/api/facts/refresh',{method:'POST',body:new URLSearchParams({workspace:p.dataset.workspace,kind:%q,csrf:csrf.value})});return r.ok?'ok':'status '+r.status})()`, kind)
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	// The request is awaited: the list must hold the bot before it is opened.
	if e := chromedp.Do(ctx, capture(&ok, chromedp.Evaluate[string](js, chromedp.EvalAwaitPromise))); e != nil || ok != "ok" {
		return fmt.Errorf("refreshing the %s list: %s", kind, ok)
	}
	return nil
}

func (h *harness) savedWorkspace() (pluginapi.Workspace, error) {
	cfg, e := config.LoadWithResolver(filepath.Join(h.home, "config.yaml"), false, func(string) string { return "" })
	if e != nil || len(cfg.Workspaces) != 1 {
		return pluginapi.Workspace{}, errors.New("cannot read the saved workflow")
	}
	return cfg.Workspaces[0].Workspace, nil
}
