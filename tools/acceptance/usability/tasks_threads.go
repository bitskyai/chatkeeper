//go:build !noslack

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Saved threads is rebuilt by its pull request (v2 PR 6), so its page is held
// to the redesign's words.
func init() { rebuiltPages["/threads"] = true }

// tasksThreads registers T17 (Saved threads).
func (h *harness) tasksThreads() {
	// The member scenarios before the area tasks end with the app stopped;
	// start it again (signed in, the first install's home) before reading.
	if h.process == nil {
		h.fixture("restart-app", h.start)
	}
	// T17: from the viewer alone, say who replied second in the newest saved
	// thread and which reactions it shows. The agent opens Saved threads from
	// the navigation and the thread from its row, and reads the thread the
	// way it reads the platform: one message after another.
	h.task("T17", func() (string, error) {
		if e := h.homePage(); e != nil {
			return "", e
		}
		if e := h.click("link", "Saved threads"); e != nil {
			return "", e
		}
		// The newest saved thread is the first one listed, as in a channel.
		var first string
		if e := h.eval(fmt.Sprintf(`(()=>{%s const es=find('link','Open thread:');return es.length?name(es[0]):''})()`, semantics), &first); e != nil || first == "" {
			return h.unavailable("a saved thread's row")
		}
		if e := h.click("link", first); e != nil {
			return "", e
		}
		var raw string
		// Each message is an article in reading order: its author is the
		// first line, its words follow.
		if e := h.eval(`JSON.stringify([...document.querySelectorAll('article')].filter(e=>e.getClientRects().length).map(e=>e.innerText))`, &raw); e != nil {
			return "", errors.New("thread inspection failed")
		}
		var messages []string
		if json.Unmarshal([]byte(raw), &messages) != nil || len(messages) < 3 {
			return "", errors.New("saved thread does not read as a message and two replies")
		}
		second := messages[2]
		author := strings.TrimSpace(strings.SplitN(second, "\n", 2)[0])
		author = strings.TrimSpace(regexp.MustCompile(`\s*(APP\s*)?\d{1,2}:\d\d\s*[AP]M.*$`).ReplaceAllString(author, ""))
		if author == "" || regexp.MustCompile(`^[UWB][A-Z0-9]{6,}$`).MatchString(author) {
			return "", errors.New("the second reply has no readable author")
		}
		// A reaction pill reads as its emoji and its count.
		pills := regexp.MustCompile(`(\p{So}[\x{FE0F}\x{200D}\p{So}\p{Sk}]*|:[a-z0-9_+'-]+:)\s*(\d+)`).FindAllStringSubmatch(messages[0]+"\n"+second, -1)
		if len(pills) == 0 {
			return "", errors.New("no reaction pill on the saved thread")
		}
		var shown []string
		for _, p := range pills {
			shown = append(shown, p[1]+" "+p[2])
		}
		return fmt.Sprintf("second reply by %s; reactions %s", author, strings.Join(shown, ", ")), nil
	})
}
