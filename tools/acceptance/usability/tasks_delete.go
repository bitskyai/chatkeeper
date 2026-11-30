//go:build !noslack

package main

import (
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/config"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// T15: changing Where while a thread waits must preserve its original undo
// window. The operator uses visible controls; APIs only arrange/observe data.
func (h *harness) tasksDelete() {
	h.task("T15", func() (string, error) {
		// Member acceptance restores the original home after stopping its
		// disposable app. Resume that home before the redesign tasks run.
		if h.process == nil {
			if e := h.start(); e != nil {
				return "", e
			}
		}
		if e := h.deleteOn(true); e != nil {
			return "", e
		}
		if e := h.carryChannelSelected(false); e != nil {
			return "", e
		}
		ref, e := h.thread()
		if e != nil {
			return "", e
		}
		at := time.Now()
		if e = h.react(h.user, ref[0].TS, true); e != nil {
			return "", e
		}
		if e = h.waitRow(ref, "Deleting in", 150*time.Second); e != nil {
			return "", e
		}
		// Like T5, authorize joining only the disposable second channel.
		h.secondJoin.Store(true)
		defer h.secondJoin.Store(false)
		if e = h.carryChannelSelected(true); e != nil {
			return "", e
		}
		if e = h.homePage(); e != nil {
			return "", e
		}
		if strings.Contains(strings.ToLower(h.row(ref)), "rule changed") {
			return "", errors.New("channel edit cancelled a covered waiting delete")
		}
		if e = h.waitRow(ref, "Deleted", 150*time.Second); e != nil {
			return "", e
		}
		if e = h.deletedAfter(ref, at.Add(time.Minute)); e != nil {
			return "", e
		}
		if e = h.present(ref, false); e != nil {
			return "", e
		}
		return "waiting thread deleted once after adding another channel, with its undo window preserved", h.once(ref)
	})
}

// Change through the visible checkbox and independently wait for the saved
// configuration, so a cancelled asynchronous save cannot falsely pass T15.
func (h *harness) carryChannelSelected(want bool) error {
	if !h.rules() || !h.has("button", "Channels") {
		return h.uiMissing("workflow channel picker")
	}
	channels, e := h.api(h.bot, "conversations.list", map[string]string{"types": "public_channel", "limit": "100"})
	if e != nil {
		return e
	}
	name := ""
	for _, c := range channels.Channels {
		if c.ID == h.secondChannel {
			name = c.Name
		}
	}
	if name == "" {
		return h.uiMissing("additional channel entry")
	}
	// A preceding edit may have left the picker open. Toggle only when
	// its entry is hidden, or the second edit would close the picker.
	if !h.has("checkbox", name) {
		if e := h.click("button", "Channels"); e != nil {
			return e
		}
	}
	if !h.has("checkbox", name) {
		return h.uiMissing("additional channel entry")
	}

	var checked string
	if e := h.eval(fmt.Sprintf(`(()=>{%s const es=find('checkbox',%q);return es.length===1&&es[0].checked?'yes':'no'})()`, semantics, name), &checked); e != nil {
		return e
	}
	if (checked == "yes") != want {
		if e := h.click("checkbox", name); e != nil {
			return e
		}
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		cfg, e := config.LoadWithResolver(filepath.Join(h.home, "config.yaml"), false, func(string) string { return "" })
		if e == nil && len(cfg.Workspaces) == 1 {
			ws := cfg.Workspaces[0].Workspace
			if !ws.AutoChannels && slices.Contains(ws.Channels, h.secondChannel) == want {
				return nil
			}
		}
		if e := h.pause(100 * time.Millisecond); e != nil {
			return e
		}
	}
	return errors.New("additional channel selection was not saved")
}
