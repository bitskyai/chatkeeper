//go:build !noslack

package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
)

// The Workflow page is rebuilt: it is held to the redesign's words.
func init() { rebuiltPages["/workflow"] = true }

// waitingEmoji reads the emoji the saved workflow shows while a thread
// waits, from the settings file: the page is believed only when what it
// says is what was saved.
func (h *harness) waitingEmoji() (string, error) {
	cfg, e := config.LoadWithResolver(filepath.Join(h.home, "config.yaml"), false, func(string) string { return "" })
	if e != nil || len(cfg.Workspaces) != 1 {
		return "", errors.New("cannot read the saved workflow")
	}
	return cfg.Workspaces[0].Workspace.Workflow.Delete.Marker, nil
}

// pickWaitingEmoji opens the waiting-emoji field on the Workflow page and
// chooses name, then waits until that is what is saved.
func (h *harness) pickWaitingEmoji(name string) error {
	if !h.rules() {
		return h.uiMissing("Workflow page")
	}
	if !h.has("button", "Waiting emoji") {
		return h.uiMissing("waiting emoji field")
	}
	if e := h.click("button", "Waiting emoji"); e != nil {
		return e
	}
	// The field opens the emoji picker (design 2.3); the emoji is found by
	// its name, as T14 finds its own.
	// The picker names an emoji in words: "flowing sand", not "flowing_sand".
	words := strings.ReplaceAll(name, "_", " ")
	if e := h.typeInto("Search all emoji", words); e != nil {
		return e
	}
	if e := h.waitFor("button", words, 5*time.Second); e != nil {
		return h.uiMissing("emoji " + name + " in the list")
	}
	if e := h.click("button", words); e != nil {
		return e
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if saved, e := h.waitingEmoji(); e == nil && saved == name {
			return nil
		}
		if e := h.pause(100 * time.Millisecond); e != nil {
			return e
		}
	}
	return errors.New("the chosen emoji was not saved")
}

// tasksWorkflow registers T12 (the Workflow page and its editor).
// Pages this area rebuilt are added to rebuiltPages in an init here.
func (h *harness) tasksWorkflow() {
	// The scenarios before this one leave the app stopped.
	if h.process == nil {
		if !h.fixture("workflow-start", h.start) {
			return
		}
	}
	_ = h.homePage()
	before, _ := h.waitingEmoji()
	// T12: "Use 👀 instead of ⏳ while a thread waits."
	h.task("T12", func() (string, error) {
		if e := h.pickWaitingEmoji("eyes"); e != nil {
			return "", e
		}
		if h.current.Clicks > 5 {
			return "", fmt.Errorf("requires ≤5 clicks, took %d", h.current.Clicks)
		}
		// The page says so too: the field now shows the new emoji.
		if e := h.waitText("👀", 5*time.Second); e != nil {
			return "", e
		}
		return "waiting emoji changed to 👀 and saved", nil
	})
	if before != "" && before != "eyes" {
		// Later scenarios look for the emoji a new install uses.
		h.fixture("restore-waiting-emoji", func() error {
			if e := h.homePage(); e != nil {
				return e
			}
			return h.pickWaitingEmoji(before)
		})
	}
	_ = h.homePage()
}
