//go:build !noslack

package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Fixture operations are separately reported so their setup clicks are not
// charged to a task whose instructions start on an already configured dashboard.
func (h *harness) fixture(id string, fn func() error) bool {
	return h.task("FIXTURE-"+id, func() (string, error) { return "prepared task starting state", fn() })
}
func (h *harness) deleteOn(want bool) error {
	if e := h.homePage(); e != nil {
		return e
	}
	if !h.rules() {
		return h.uiMissing("Rules page")
	}
	var state string
	e := h.eval(fmt.Sprintf(`(()=>{%s const es=[...find('switch','Delete'),...find('checkbox','Delete')];if(es.length!==1)return 'missing';const e=es[0];return String(e.getAttribute('aria-checked')==='true'||e.checked===true)})()`, semantics), &state)
	if e != nil || state == "missing" {
		return h.uiMissing("delete toggle")
	}
	if (state == "true") != want {
		if e = h.toggleDelete(); e != nil {
			return e
		}
		if want {
			if !consent(h.text()) {
				return errors.New("explicit one-minute delete consent missing")
			}
			if h.has("button", "Continue") {
				if e = h.click("button", "Continue"); e != nil {
					return e
				}
			}
		}
	}
	// The rule saves asynchronously. Observe its committed state before
	// navigating, so a slow save is not cancelled by leaving the page.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := h.eval(fmt.Sprintf(`(()=>{%s const es=[...find('switch','Delete'),...find('checkbox','Delete')];return es.length===1 ? String(es[0].getAttribute('aria-checked')==='true'||es[0].checked===true) : 'missing'})()`, semantics), &state); err != nil {
			return err
		}
		if state == fmt.Sprint(want) {
			return h.homePage()
		}
		if err := h.pause(50 * time.Millisecond); err != nil {
			return err
		}
	}
	return errors.New("delete toggle did not finish saving")
}
func consent(s string) bool {
	s = strings.ToLower(s)
	// All key effects must be visible together; a nav label saying Delete is
	// insufficient consent to use an installer's authority.
	return strings.Contains(s, "saves") && strings.Contains(s, "thread") && strings.Contains(s, "deletes") && strings.Contains(s, "1") && strings.Contains(s, "minute")
}
func (h *harness) ownerOnly() error {
	if e := h.homePage(); e != nil {
		return e
	}
	if !h.rules() {
		return h.uiMissing("Rules page")
	}
	label := "Who"
	if !h.has("button", label) {
		label = "you"
	}
	if e := h.click("button", label); e != nil {
		return e
	}
	if !h.has("radio", "You") {
		return errors.New("installer-only choice unavailable")
	}
	if e := h.click("radio", "You"); e != nil {
		return e
	}
	return h.homePage()
}
func rowExpression(rootText string) string {
	return fmt.Sprintf(`(()=>{const rows=[...document.querySelectorAll('tr,li,article,[role="row"],[role="listitem"]')].filter(e=>e.getClientRects().length&&e.innerText.includes(%q));rows.sort((a,b)=>a.innerText.length-b.innerText.length);return rows[0]?.innerText||''})()`, rootText)
}
func (h *harness) row(ref []message) string {
	var text string
	_ = h.eval(rowExpression(ref[0].Text), &text)
	return text
}

// Home reloads its thread rows every pageRefresh, and a row can gain a chip a
// moment after the one before it ("Saved" is shown before the delete is
// scheduled). A wait of one interval or less can end just before the refresh
// that shows the chip, so the shortest wait for a row covers two and a margin.
const (
	pageRefresh = 5 * time.Second
	refreshWait = 2*pageRefresh + 5*time.Second
)

func (h *harness) waitRow(ref []message, words string, d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if strings.Contains(h.row(ref), words) {
			return nil
		}
		if e := h.pause(250 * time.Millisecond); e != nil {
			return e
		}
	}
	return fmt.Errorf("current test thread did not show %s", words)
}
func (h *harness) clickRow(ref []message, role, label string) error {
	var ok string
	e := h.eval(fmt.Sprintf(`(()=>{%s const rows=[...document.querySelectorAll('tr,li,article,[role="row"],[role="listitem"]')].filter(e=>visible(e)&&e.innerText.includes(%q));rows.sort((a,b)=>a.innerText.length-b.innerText.length);const row=rows[0];const es=find(%q,%q).filter(e=>row?.contains(e));if(es.length!==1)return 'missing';es[0].click();return 'ok'})()`, semantics, ref[0].Text, role, label), &ok)
	if e != nil || ok != "ok" {
		return errors.New("current thread action missing or ambiguous")
	}
	h.current.Clicks++
	if e = h.pause(150 * time.Millisecond); e != nil {
		return e
	}
	return h.snapshot("thread-action")
}

// waitFor waits until a control with this role and name is on the screen,
// as a person waits for a list to open before choosing from it.
func (h *harness) waitFor(role, label string, d time.Duration) error {
	for deadline := time.Now().Add(d); !h.has(role, label); {
		if time.Now().After(deadline) {
			return fmt.Errorf("did not see %s %s before deadline", role, label)
		}
		if e := h.pause(100 * time.Millisecond); e != nil {
			return e
		}
	}
	return nil
}
