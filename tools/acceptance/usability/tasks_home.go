//go:build !noslack

package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// Home is rebuilt: it is held to the redesign's word list.
func init() { rebuiltPages["/"] = true }

// slowOnce makes the synthetic API answer the app's next thread read with
// "slow down" (HTTP 429), once.
var slowOnce atomic.Bool

// slowFor is how long the synthetic API asks the app to wait.
const slowFor = 20 * time.Second

var continuesAt = regexp.MustCompile(`It will continue at ([0-9]{1,2}:[0-9]{2} [AP]M) \(in ([0-9]+ (?:seconds?|minutes?))\)`)

// tasksHome registers T10 and T11 (Home, the capability report, the slow-down notice).
// Pages this area rebuilt are added to rebuiltPages in an init here.
func (h *harness) tasksHome() {
	// The synthetic workspace is on the Free plan from here on, and can be
	// told to slow the app down. The app is restarted without its kept copy
	// of the workspace so that it reads the plan again; nothing else answers
	// while the answers are changed.
	h.fixture("T10-plan", func() error {
		if h.fake == nil {
			return h.homePage()
		}
		h.stop()
		// What ChatKeeper read about the workspace is kept across restarts
		// (the plan for six hours), so the copy it kept is removed: it is
		// a cache, and without it the plan is read again at the start.
		if e := os.Remove(filepath.Join(h.home, "state", "snapshots.json")); e != nil && !os.IsNotExist(e) {
			return errors.New("could not remove what was kept about the workspace")
		}
		h.fake.Overrides["team.billing.info"] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"plan":"free"}`))
		}
		for _, method := range []string{"conversations.replies", "reactions.get", "conversations.history"} {
			answer := h.fake.Overrides[method]
			h.fake.Overrides[method] = func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer "+h.bot && slowOnce.CompareAndSwap(true, false) {
					w.Header().Set("Retry-After", "20")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				answer(w, r)
			}
		}
		if e := h.start(); e != nil {
			return errors.New("restart failed")
		}
		return h.homePage()
	})
	h.task("T10", func() (string, error) {
		// "Why can't I use Workflow Builder steps?": Home, What works.
		started := time.Now()
		if !h.has("button", "What works") {
			return h.unavailable("What works list on Home")
		}
		if e := h.click("button", "What works"); e != nil {
			return "", e
		}
		const answer = "Workflow Builder steps need a paid Slack plan. Your workspace is on Free."
		if e := h.waitText(answer, 10*time.Second); e != nil {
			if h.fake == nil && !strings.Contains(h.text(), "Workflow Builder steps") {
				return missing + ": this workspace's app cannot read the plan yet (live gate G1)", nil
			}
			if h.fake == nil && !strings.Contains(h.text(), "paid Slack plan") {
				return "this workspace is not on the Free plan; Home says what its Workflow Builder steps need", nil
			}
			return "", errors.New("the screen does not say why Workflow Builder steps are unavailable")
		}
		if took := time.Since(started); took > 10*time.Second {
			return "", errors.New("the answer took more than 10 seconds to find")
		}
		if !h.has("link", "Open Workflow") {
			return "", errors.New("the reason has no way on")
		}
		return "answered from Home in one click: " + answer + " The built-in workflow does the same job.", nil
	})
	if h.fake == nil {
		// A real workspace cannot be made to slow ChatKeeper down on request.
		return
	}
	// "ChatKeeper stopped for a moment; why, and when does it continue?"
	slowedDown := func() (string, error) {
		ref, e := h.thread()
		if e != nil {
			return "", e
		}
		slowOnce.Store(true)
		if e = h.react(h.user, ref[0].TS, true); e != nil {
			return "", e
		}
		if e = h.waitText("asked ChatKeeper to slow down", 150*time.Second); e != nil {
			return h.unavailable("slow-down line on Home")
		}
		seen := time.Now()
		text := h.text()
		m := continuesAt.FindStringSubmatch(text)
		if m == nil || !strings.Contains(text, "Nothing is lost; marked threads are saved as soon as it resumes.") {
			return "", errors.New("the line does not say when ChatKeeper continues and that nothing is lost")
		}
		if !strings.Contains(text, "Slowed down by Slack · continues") {
			return "", errors.New("the status word does not say ChatKeeper was slowed down")
		}
		if e = h.snapshot("slowed"); e != nil {
			return "", e
		}
		// It clears itself, and the marked thread is saved as promised.
		for strings.Contains(h.text(), "asked ChatKeeper to slow down") {
			if time.Since(seen) > slowFor+15*time.Second {
				return "", errors.New("the slow-down line did not clear itself")
			}
			if e = h.pause(500 * time.Millisecond); e != nil {
				return "", e
			}
		}
		if e = h.waitRow(ref, "Saved", 150*time.Second); e != nil {
			return "", errors.New("the marked thread was not saved after the slow-down")
		}
		return "Home said: Slack asked ChatKeeper to slow down; it continues at " + m[1] + " (in " + m[2] + "). The line cleared itself and the marked thread was saved.", nil
	}
	_ = h.homePage()
	h.task("T11", slowedDown)
	// The same after a restart (design 4.4, PR 1b): what ChatKeeper kept
	// about the workspace is read from its copy, and a slow-down is still
	// said, cleared and followed by the save.
	if h.fixture("T11-restart", func() error {
		// A slow-down not yet answered would meet the restart's own reads.
		slowOnce.Store(false)
		h.stop()
		if e := h.start(); e != nil {
			return errors.New("restart failed")
		}
		// The start reads every marked thread again and uses most of the
		// minute's calls for it. Nobody marks a thread in the second
		// ChatKeeper starts; the task begins once that minute is over.
		if e := h.pause(75 * time.Second); e != nil {
			return e
		}
		return h.homePage()
	}) {
		h.task("T11-restart", slowedDown)
	}
}
