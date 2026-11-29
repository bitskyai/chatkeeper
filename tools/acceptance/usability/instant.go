//go:build !noslack

package main

import (
	"errors"
	"fmt"
	"time"
)

// Instant mode is an optional dashboard action, never a third T1 paste.
func (h *harness) enableInstant() error {
	if e := h.homePage(); e != nil {
		return e
	}
	role, label := "link", "Make it instant"
	if !h.has(role, label) {
		label = "Enable instant capture"
	}
	if !h.has(role, label) {
		role, label = "button", "Make it instant"
	}
	if !h.has(role, label) {
		return h.uiMissing("optional instant-mode card")
	}
	if e := h.click(role, label); e != nil {
		return e
	}
	field := "App-level token"
	if !h.has("textbox", field) {
		field = "Instant mode"
	}
	if !h.has("textbox", field) {
		field = "Paste the tokens"
	}
	var ok string
	before := h.socketConnections.Load()
	e := h.eval(fmt.Sprintf(`(()=>{%s const es=find('textbox',%q);if(es.length!==1)return 'missing';const e=es[0];e.value=%q;e.dispatchEvent(new InputEvent('input',{bubbles:true,inputType:'insertFromPaste',data:%q}));return 'ok'})()`, semantics, field, h.appToken, h.appToken), &ok)
	if e != nil || ok != "ok" {
		return errors.New("instant-mode token field unavailable")
	}
	h.current.Pastes++
	if h.has("button", "Test connection") {
		if e = h.click("button", "Test connection"); e != nil {
			return e
		}
	}
	// Credential tests and the runtime both perform genuine socket handshakes.
	deadline := time.Now().Add(3 * time.Second)
	for h.socketConnections.Load() == before && time.Now().Before(deadline) {
		if e = h.pause(100 * time.Millisecond); e != nil {
			return e
		}
	}
	if h.socketConnections.Load() == before {
		return errors.New("instant token did not establish a socket within three seconds")
	}
	if h.has("button", "Save and enable") {
		if e = h.click("button", "Save and enable"); e != nil {
			return e
		}
	} else if h.has("button", "Save") {
		if e = h.click("button", "Save"); e != nil {
			return e
		}
	}
	h.instant = true
	return h.homePage()
}
