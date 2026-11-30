//go:build !noslack

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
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
	var trigger []string
	h.task("T13", func() (string, error) {
		if e := h.workflowPage(); e != nil {
			return "", e
		}
		if !h.has("button", "Choose people or apps") {
			return notPlaced("people and apps picker")
		}
		if e := h.refreshList("people"); e != nil {
			return "", e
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
		if e := h.click("button", "Done"); e != nil {
			return "", e
		}
		if e := h.saveWorkflow(); e != nil {
			return "", e
		}
		if h.current.Clicks > 6 {
			return "", fmt.Errorf("%d clicks, at most 6", h.current.Clicks)
		}
		ws, e := h.savedWorkspace()
		if e != nil {
			return "", e
		}
		if h.fake != nil && !slices.Contains(ws.CleanupApproval().Owners, fakeBot) {
			return "", errors.New("the saved workflow does not let Deploy Bot delete")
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
			return notPlaced("emoji picker for the trigger")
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
		if e := h.saveWorkflow(); e != nil {
			return "", e
		}
		ws, e := h.savedWorkspace()
		if e != nil {
			return "", e
		}
		if !slices.Contains(ws.Trigger.Reactions, "recycle") {
			return "", fmt.Errorf("trigger is %v", ws.Trigger.Reactions)
		}
		return "trigger changed to ♻️ by searching, without scrolling", nil
	})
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

// saveWorkflow saves the editor and accepts the confirmation a new deleter
// asks for.
func (h *harness) saveWorkflow() error {
	if !h.has("button", "Save changes") {
		return errors.New("no Save changes button")
	}
	if e := h.click("button", "Save changes"); e != nil {
		return e
	}
	for _, label := range []string{"Allow them to delete", "Yes, allow", "Confirm"} {
		if h.has("button", label) {
			return h.click("button", label)
		}
	}
	return nil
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
	if e := h.eval(js, &ok); e != nil || ok != "ok" {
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

// notPlaced reports a picker the Workflow page does not show yet. Placing
// the pickers is the Workflow editor's work (design §4.3, PR 2), so until
// then the task is incomplete acceptance, never a pass and never blamed on
// the pickers themselves.
func notPlaced(what string) (string, error) {
	return missing + ": " + what + " not placed on the Workflow page yet", nil
}
