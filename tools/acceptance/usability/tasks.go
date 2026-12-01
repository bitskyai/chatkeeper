//go:build !noslack

package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/config"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

func (h *harness) tasks() {
	// The app declares its flow independently of the controls under test.
	// Never bypass the wizard by writing config.
	h.baseline, _ = h.thread()
	if len(h.baseline) == 4 {
		_ = h.react(h.user, h.baseline[0].TS, true)
	}
	ready := h.task("T1", func() (string, error) { return h.setup(false) })
	if !ready && !h.configured {
		setupMissing := h.report.Results[len(h.report.Results)-1].Status == missing
		for _, id := range []string{"T2", "T3", "T4", "T5", "T6", "T7", "T8", "T9", "6.3-default", "6.3-cancel", "6.3-non-owner", "6.3-before-install", "6.3-polling", "6.3-crash", "6.4-delete-off", "6.5-member"} {
			h.task(id, func() (string, error) {
				if !setupMissing {
					return "", errors.New("blocked by failed T1")
				}
				return h.unavailable("requires completed three-screen setup and Rules UI")
			})
		}
		return
	}
	h.fixture("finish-setup", h.finishSetup)
	_ = h.homePage()
	h.task("T2", func() (string, error) {
		s := strings.ToLower(h.text())
		for _, clue := range []string{"you", "react", "channel", "saves", "1", "minute"} {
			if !strings.Contains(s, clue) {
				return "", errors.New("dashboard does not explain all five rule facts")
			}
		}
		cfg, e := config.LoadWithResolver(filepath.Join(h.home, "config.yaml"), false, func(string) string { return "" })
		if e != nil || len(cfg.Workspaces) != 1 {
			return "", errors.New("cannot verify dashboard rule facts")
		}
		ws := cfg.Workspaces[0].Workspace
		// The folder is named in words; its path is the tooltip.
		var folder string
		_ = h.eval(fmt.Sprintf(`[...document.querySelectorAll('[title]')].some(e=>e.title===%q&&/chatkeeper folder/i.test(e.innerText))?'ok':''`, ws.Storage), &folder)
		if folder != "ok" && !strings.Contains(s, strings.ToLower(ws.Storage)) || (!strings.Contains(s, "🗄") && !strings.Contains(s, "file_cabinet")) {
			return "", errors.New("dashboard omits actual archive folder or selected reaction")
		}
		return "dashboard names who, reaction, channels, destination and delay", nil
	})
	h.task("T3", func() (string, error) {
		if !h.rules() {
			return h.unavailable("Rules page")
		}
		if !h.has("checkbox", "Delete") && !h.has("switch", "Delete") {
			return h.unavailable("delete toggle")
		}
		if e := h.toggleDelete(); e != nil {
			return "", e
		}
		return "save-only sentence", h.waitText("leaves it in Slack", 5*time.Second)
	})
	var pending []message
	pendingReady := h.fixture("T4", func() error {
		if e := h.deleteOn(true); e != nil {
			return e
		}
		var e error
		pending, e = h.thread()
		if e != nil {
			return e
		}
		if e = h.react(h.user, pending[0].TS, true); e != nil {
			return e
		}
		return h.waitRow(pending, "Deleting in", 150*time.Second)
	})
	h.task("T4", func() (string, error) {
		if !pendingReady {
			if h.report.Results[len(h.report.Results)-1].Status == missing {
				return h.unavailable("pending-thread action requires Rules page")
			}
			return "", errors.New("could not prepare a pending thread")
		}
		if !h.has("button", "Keep in Slack") {
			return h.unavailable("pending thread Keep in Slack action")
		}
		if e := h.clickRow(pending, "button", "Keep in Slack"); e != nil {
			return "", e
		}
		return "pending delete cancelled", h.waitRow(pending, "Kept in Slack", 5*time.Second)
	})
	_ = h.homePage()
	h.task("T5", func() (string, error) {
		// The inline controls live on the Rules sentence (design §2.2); the
		// dashboard shows the sentence with Edit rule (§5). Opening Rules is
		// one of the task's clicks.
		if !h.rules() {
			return h.unavailable("Rules page")
		}
		if !h.has("button", "Channels") {
			return h.unavailable("inline channel picker")
		}
		if e := h.click("button", "Channels"); e != nil {
			return "", e
		}
		channels, e := h.api(h.bot, "conversations.list", map[string]string{"types": "public_channel", "limit": "100"})
		if e != nil {
			return "", e
		}
		otherName, otherID := "", ""
		for _, c := range channels.Channels {
			if c.ID == h.secondChannel && !c.Member && !c.Private {
				otherName, otherID = c.Name, c.ID
				break
			}
		}
		if otherName == "" {
			return "", errors.New("CK_SECOND_CHANNEL must name an additional public channel the bot has not joined")
		}
		if !h.has("checkbox", otherName) {
			return h.unavailable("public channel picker entry")
		}
		h.secondJoin.Store(true)
		defer h.secondJoin.Store(false)
		if e := h.click("checkbox", otherName); e != nil {
			return "", e
		}
		// The picker saves and joins in the background; a real workspace
		// answers later than the synthetic one.
		joined := false
		for deadline := time.Now().Add(15 * time.Second); !joined && time.Now().Before(deadline); {
			info, e := h.api(h.bot, "conversations.info", map[string]string{"channel": otherID})
			if e != nil {
				return "", e
			}
			var c struct {
				Member bool `json:"is_member"`
			}
			if json.Unmarshal(info.Channel, &c) == nil && c.Member {
				joined = true
			} else if e = h.pause(250 * time.Millisecond); e != nil {
				return "", e
			}
		}
		if !joined {
			return "", errors.New("selected public channel was not joined")
		}
		if e := h.click("checkbox", otherName); e != nil {
			return "", e
		}
		return "public channel selected and joined without leaving ChatKeeper", nil
	})
	_ = h.homePage()
	h.task("T6", func() (string, error) {
		if !h.rules() {
			return h.unavailable("Rules page")
		}
		if !h.has("button", "you") {
			return h.unavailable("owner picker")
		}
		if e := h.click("button", "you"); e != nil {
			return "", e
		}
		auth, e := h.api(h.second, "auth.test", nil)
		if e != nil {
			return "", e
		}
		info, e := h.api(h.bot, "users.info", map[string]string{"user": auth.UserID})
		if e != nil {
			return "", e
		}
		var member struct {
			Name    string `json:"name"`
			Profile struct {
				DisplayName string `json:"display_name"`
			} `json:"profile"`
		}
		if json.Unmarshal(info.User, &member) != nil {
			return "", errors.New("cannot read second account name")
		}
		name := member.Profile.DisplayName
		if name == "" {
			name = member.Name
		}
		if name == "" {
			return "", errors.New("second account has no display name")
		}
		// The Workflow page lists people in the people picker (design
		// 2.3); opening it is one of the task's clicks.
		if !h.has("checkbox", name) && h.has("button", "Choose people or apps") {
			if e := h.click("button", "Choose people or apps"); e != nil {
				return "", e
			}
			if e := h.waitFor("checkbox", name, 5*time.Second); e != nil {
				return "", e
			}
		}
		if !h.has("checkbox", name) {
			return h.unavailable("second account picker; select configured second member")
		}
		if e := h.click("checkbox", name); e != nil {
			return "", e
		}
		return "second owner warning", h.waitText("will be able to delete", 5*time.Second)
	})
	h.fixture("restore-owner", h.ownerOnly)
	h.repairScenarios()
	_ = h.homePage()
	h.task("T8", func() (string, error) {
		if len(h.lastDeleted) == 0 || !h.has("link", "Open saved copy") {
			return h.unavailable("saved-copy action on dashboard")
		}
		if e := h.clickRow(h.lastDeleted, "link", "Open saved copy"); e != nil {
			return "", e
		}
		return "saved copy opens", h.waitText("Deleted", 5*time.Second)
	})
	if h.appToken != "" {
		h.fixture("instant", h.enableInstant)
	}
	h.liveScenarios()
	h.memberScenarios()
	// The redesign's tasks, one file per area. A pull request adds its tasks
	// in its own file and nowhere else.
	h.tasksHome()
	h.tasksWorkflow()
	h.tasksPickers()
	h.tasksDelete()
	h.tasksSetup()
	h.tasksThreads()
	h.tasksActivity()
	h.tasksSettings()
	h.tasksBuilder()
}
func (h *harness) rules() bool {
	// The page is called Workflow since the redesign (design 2).
	if title := strings.TrimSpace(h.heading()); strings.EqualFold(title, "Rules") || strings.EqualFold(title, "Workflow") {
		return true
	}
	// The dashboard opens a workspace's Rules page from its rule sentence
	// with "Edit rule" (design §5); a link named Rules is accepted too.
	for _, label := range []string{"Rules", "Edit rule", "Edit workflow"} {
		if h.has("link", label) {
			return h.click("link", label) == nil
		}
	}
	return false
}
func (h *harness) heading() string {
	var s string
	_ = h.eval(`document.querySelector('h1')?.innerText||''`, &s)
	return s
}
func (h *harness) toggleDelete() error {
	if h.has("switch", "Delete") {
		return h.click("switch", "Delete")
	}
	return h.click("checkbox", "Delete")
}

// finishSetup leaves the wizard through its always-enabled Finish button.
func (h *harness) finishSetup() error {
	if !h.has("button", "Finish") {
		return errors.New("setup has no Finish button")
	}
	return h.click("button", "Finish")
}
func (h *harness) homePage() error { return chromedp.Do(h.ctx, chromedp.Navigate(h.base+"/")) }

func (h *harness) setup(member bool) (string, error) {
	h.configured = false
	if e := h.snapshot("first-screen"); e != nil {
		return "", e
	}
	if h.has("button", "Connect Slack") {
		if e := h.click("button", "Connect Slack"); e != nil {
			return "", e
		}
	}
	if !h.has("textbox", "Paste the tokens") {
		return h.unavailable("combined token connect screen")
	}
	if e := h.paste("Paste the tokens", h.bot); e != nil {
		return "", e
	}
	if e := h.paste("Paste the tokens", h.user); e != nil {
		return "", e
	}
	if regexp.MustCompile(`Step [0-9]+ of (?:[4-9]|[0-9]{2,})`).MatchString(h.text()) {
		return h.unavailable("three-screen wizard; current flow has more than three steps")
	}
	// Continue waits for "what works here" to be read for the pasted tokens;
	// a person waits for the button, and so does the task.
	if e := h.waitEnabled("button", "Continue", 15*time.Second); e != nil {
		return "", e
	}
	if e := h.click("button", "Continue"); e != nil {
		return "", e
	}
	if member && !strings.Contains(strings.ToLower(h.text()), "not a slack admin") {
		return "", errors.New("member delete limit not stated before consent")
	}
	if !consent(h.text()) {
		return h.unavailable("delete consent sentence")
	}
	if e := h.click("button", "Continue"); e != nil {
		return "", e
	}
	if err := h.waitForInitialScan(); err != nil {
		return "", err
	}
	if !h.has("button", "Post a test thread") {
		return h.unavailable("wizard test-thread action")
	}
	if e := h.click("button", "Post a test thread"); e != nil {
		return "", e
	}
	second := h.second
	if member {
		h.second = h.user
	}
	ref, e := h.thread()
	h.second = second
	if e != nil {
		return "", e
	}
	if e = h.react(h.user, ref[0].TS, true); e != nil {
		return "", e
	}
	if e = h.waitRow(ref, "Saved", 150*time.Second); e != nil {
		return "", e
	}
	if e = h.waitRow(ref, "Deleted", 90*time.Second); e != nil {
		return "", e
	}
	if e = h.present(ref, false); e != nil {
		return "", e
	}
	if e = h.archive(ref); e != nil {
		return "", e
	}
	h.lastDeleted = ref
	// T1 ends when the marked thread is saved and deleted (design §6.1). Leaving
	// the wizard is finishSetup's fixture, so the dashboard behind Finish is not
	// counted as a fourth setup screen.
	h.configured = true
	return "first thread saved and deleted", nil

}

// waitForInitialScan keeps fixture reactions after the initial safety scan.
func (h *harness) waitForInitialScan() error {
	failure := errors.New("initial safety scan did not arm channel")
	uri := url.URL{Scheme: "file", Path: filepath.Join(h.home, "state", "app.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return failure
	}
	defer db.Close()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); {
		var n int
		if db.QueryRow("SELECT count(*) FROM delete_armed").Scan(&n) == nil && n > 0 {
			return nil
		}
		if err := h.pause(100 * time.Millisecond); err != nil {
			return err
		}
	}
	return failure
}

// settled waits until ChatKeeper has finished the check that follows a
// change to the workflow. Until then a marked thread counts as marked
// before the change and is kept (design 3, #95), so a fixture thread posted
// earlier proves nothing. A person who edits the workflow and then finds a
// thread in Slack takes far longer than this script; the wait stands in for
// that, and is bounded: a check that takes longer fails the fixture.
func (h *harness) settled(patience time.Duration) error {
	uri := url.URL{Scheme: "file", Path: filepath.Join(h.home, "state", "app.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil
	}
	defer db.Close()
	// A change saved a moment ago starts its check in the same moment.
	if info, e := os.Stat(filepath.Join(h.home, "config.yaml")); e == nil {
		if wait := time.Until(info.ModTime().Add(time.Second)); wait > 0 {
			if e := h.pause(wait); e != nil {
				return e
			}
		}
	}
	for end := time.Now().Add(patience); ; {
		var deleting, armed, all int
		// No row: Delete is off (or nothing is set up), nothing to wait for.
		if db.QueryRow("SELECT count(*), coalesce(max(all_armed),0) FROM delete_epochs").Scan(&deleting, &all) != nil || deleting == 0 || all > 0 {
			return nil
		}
		// The channel the fixture threads are posted in is the one that must
		// have been checked: with two channels in the workflow the empty one
		// is done first, and a thread marked then is still kept.
		query, args := "SELECT count(*) FROM delete_armed WHERE channel=?", []any{h.channel}
		if cfg, e := config.LoadWithResolver(filepath.Join(h.home, "config.yaml"), false, func(string) string { return "" }); e == nil && len(cfg.Workspaces) == 1 {
			if ws := cfg.Workspaces[0].Workspace; !ws.AutoChannels && !slices.Contains(ws.Channels, h.channel) {
				// Not a channel of the workflow: it is never checked.
				query, args = "SELECT count(*) FROM delete_armed", nil
			}
		}
		if db.QueryRow(query, args...).Scan(&armed) == nil && armed > 0 {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("the check after the workflow change did not finish in %s", patience)
		}
		if e := h.pause(250 * time.Millisecond); e != nil {
			return e
		}
	}
}
