//go:build !noslack

package main

import (
	"context"
	"errors"
	"fmt"
	cdppage "github.com/chromedp/cdproto/page"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

func init() { rebuiltPages["/settings"] = true; rebuiltPages["/settings/advanced"] = true }

// Settings acceptance uses only visible controls. Fixtures create an empty
// Desktop/Backups folder; neither task types a filesystem path.
func (h *harness) tasksSettings() {
	if h.process == nil {
		if e := h.start(); e != nil {
			h.task("T19", func() (string, error) { return "", e })
			h.task("T20", func() (string, error) { return "", e })
			return
		}
	}
	h.settingsTasks()
}

func (h *harness) settingsTasks() {
	h.task("T19", func() (string, error) {
		dest := filepath.Join(h.home, "Desktop", "Backups")
		if e := os.MkdirAll(dest, 0700); e != nil {
			return "", e
		}
		if e := chromedp.Do(h.ctx, chromedp.Navigate(h.base+"/settings/")); e != nil {
			return "", e
		}
		if !h.has("link", "Change folder") {
			return h.unavailable("in-page folder picker (native dialog needs macOS live gate G6)")
		}
		if e := h.settingsClick("link", "Change folder"); e != nil {
			return "", e
		}
		// The desktop data folder starts under HOME/ChatKeeper; browse up to
		// HOME, then Desktop/Backups. Names, not hidden paths, guide each click.
		for i := 0; i < 6 && !h.has("link", "Desktop"); i++ {
			if e := h.settingsClick("link", "Up one folder"); e != nil {
				return "", e
			}
		}
		for _, name := range []string{"Desktop", "Backups"} {
			if e := h.settingsClick("link", name); e != nil {
				return "", e
			}
		}
		if e := h.settingsClick("button", "Use this folder"); e != nil {
			return "", e
		}
		if e := h.waitText("free", 5*time.Second); e != nil {
			return "", e
		}
		if e := h.settingsClick("button", "Move saved threads"); e != nil {
			return "", e
		}
		if e := h.waitText("was kept", 30*time.Second); e != nil {
			return "", e
		}
		if h.current.Typed != 0 {
			return "", errors.New("folder picker required typing")
		}
		return "Moved to Desktop/Backups using visible folders; old folder kept; zero typed characters", nil
	})
	h.task("T20", func() (string, error) {
		if e := chromedp.Do(h.ctx, chromedp.Navigate(h.base+"/settings/")); e != nil {
			return "", e
		}
		if e := h.settingsClick("link", "Change tokens"); e != nil {
			return "", e
		}
		if !strings.Contains(strings.ToLower(h.text()), "token") {
			return "", errors.New("change tokens did not open Connect")
		}
		// The approved PR8 deviation ends at Connect. PR5 acceptance owns
		// the platform token-page links; Settings must not duplicate them.
		return "Change tokens opens Connect in one click; external token-page links are PR 5 acceptance", nil
	})
}

// Every Settings picker control navigates. Wait for the next document before
// capturing it; a fixed pause can capture the previous page during a move.
func (h *harness) settingsClick(role, label string) error {
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	loaded := make(chan struct{}, 1)
	if e := chromedp.Listen(ctx, func(event any) {
		if _, ok := event.(*cdppage.EventLoadEventFired); ok {
			select {
			case loaded <- struct{}{}:
			default:
			}
		}
	}); e != nil {
		return e
	}
	var result string
	if e := h.eval(fmt.Sprintf(`(()=>{%s const es=find(%q,%q);if(es.length!==1||es[0].disabled)return 'unavailable';es[0].click();return 'ok'})()`, semantics, role, label), &result); e != nil {
		return e
	}
	if result != "ok" {
		return fmt.Errorf("missing or ambiguous %s: %s", role, label)
	}
	h.current.Clicks++
	select {
	case <-loaded:
	case <-ctx.Done():
		return ctx.Err()
	}
	return h.snapshot("click")
}
