//go:build !noslack

package web_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/zalando/go-keyring"
)

// TestBrowserHelpPopovers checks the "?" popovers in headless Chrome: hover,
// keyboard focus and tap open them, Esc and outside clicks close them, and
// aria-expanded follows. With CHATKEEPER_E2E_ARTIFACTS set, a screenshot of
// every popover is written there (CI uploads them).
func TestBrowserHelpPopovers(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 to run headless Chrome")
	}
	keyring.MockInit()
	fake := slacktest.New(t)
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.yaml"), []byte("workspaces: []\n"), 0600)
	a, e := web.NewApp(web.Options{Home: home, Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch-token", HTTP: fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	server := httptest.NewServer(a)
	defer server.Close()
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.WindowSize(1280, 900))...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if e := chromedp.Do(ctx, actions...); e != nil {
			t.Fatal(e)
		}
	}
	title := func(s string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](fmt.Sprintf("document.querySelector('h1')?.textContent === %q", s))
	}
	artifacts := os.Getenv("CHATKEEPER_E2E_ARTIFACTS")
	if artifacts != "" {
		if e := os.MkdirAll(artifacts, 0755); e != nil {
			t.Fatal(e)
		}
	}
	// state reports whether the n-th popover is visible and its aria-expanded.
	state := func(n int) (bool, string) {
		t.Helper()
		var out struct {
			Shown    bool
			Expanded string
		}
		run(chromedp.Sleep(50*time.Millisecond), browserEvaluate(fmt.Sprintf(`(() => { const h = document.querySelectorAll('[data-help]')[%d]; return {Shown: getComputedStyle(h.querySelector('.help-pop')).display !== 'none', Expanded: h.querySelector('.help-toggle').getAttribute('aria-expanded')}; })()`, n), &out))
		return out.Shown, out.Expanded
	}
	want := func(n int, shown bool, why string) {
		t.Helper()
		got, expanded := state(n)
		if got != shown || expanded != fmt.Sprint(shown) {
			t.Fatalf("%s: popover %d shown=%v aria-expanded=%s, want %v", why, n, got, expanded, shown)
		}
	}
	center := func(sel string) (float64, float64) {
		t.Helper()
		var p []float64
		run(browserEvaluate(fmt.Sprintf(`(() => { const e = document.querySelector(%q); e.scrollIntoView({block: 'center'}); const r = e.getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; })()`, sel), &p))
		return p[0], p[1]
	}
	away := func() { run(chromedp.MouseEvent(chromedp.MouseMoved, 2, 2)) }
	nth := func(n int) string {
		var id string
		run(browserEvaluate(fmt.Sprintf(`document.querySelectorAll('[data-help]')[%d].querySelector('.help-pop').id`, n), &id))
		return "#" + id
	}
	shoot := func(n int, name string) {
		t.Helper()
		pop := nth(n)
		// Wait for the popover's images so the artifact shows them.
		run(chromedp.Poll[chromedp.Void](fmt.Sprintf(`[...document.querySelectorAll('%s img')].every(i => i.complete && i.naturalWidth > 0)`, pop), chromedp.WithPollingTimeout(10*time.Second)))
		var vis struct{ Inside bool }
		run(browserEvaluate(fmt.Sprintf(`(() => { const r = document.querySelector('%s').getBoundingClientRect(); return {Inside: r.left >= 0 && r.right <= document.documentElement.clientWidth + 1}; })()`, pop), &vis))
		if !vis.Inside {
			t.Errorf("popover %s overflows the viewport horizontally", name)
		}
		if artifacts == "" {
			return
		}
		// Show the whole popover (it normally scrolls) for the artifact.
		var b []byte
		run(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.querySelector('%s .help-card').style.maxHeight = 'none'`, pop)), browserCapture(&b, chromedp.Screenshot(chromedp.CSS(pop))), chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.querySelector('%s .help-card').style.removeProperty('max-height')`, pop)))
		if e := os.WriteFile(filepath.Join(artifacts, name+".png"), b, 0644); e != nil {
			t.Fatal(e)
		}
	}
	keys := func() []string {
		var k []string
		run(browserEvaluate(`[...document.querySelectorAll('[data-help] .help-toggle')].map(b => b.dataset.helpKey)`, &k))
		return k
	}

	nav := func(sel, want string) {
		t.Helper()
		if _, e := chromedp.RunResponse(ctx, chromedp.Click(chromedp.CSS(sel))); e != nil {
			t.Fatal(e)
		}
		run(title(want))
	}
	// CSP: count securitypolicyviolation events on every page (sessionStorage
	// survives navigations); the total must stay 0.
	run(chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, e := cdp.Call(ctx, target, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `document.addEventListener('securitypolicyviolation', () => sessionStorage.setItem('csp', String(+(sessionStorage.getItem('csp') || 0) + 1)))`})
		return e
	}))
	run(chromedp.Navigate(a.LaunchURL(server.URL)), title("What would you like to connect?"))
	nav("form:has(input[value=slack]) button", "Create your Slack app")
	run(chromedp.Poll[chromedp.Void](`document.querySelector('details.perms[open]') !== null`))
	if artifacts != "" {
		var b []byte
		run(browserCapture(&b, chromedp.FullScreenshot(80)))
		if e := os.WriteFile(filepath.Join(artifacts, "wizard-first-step.jpg"), b, 0644); e != nil {
			t.Fatal(e)
		}
	}
	first := keys()
	if len(first) < 8 {
		t.Fatalf("first step has %d help popovers: %v", len(first), first)
	}
	want(0, false, "initially closed")

	// Hover opens, leaving closes.
	x, y := center(`[data-help] .help-toggle`)
	run(chromedp.MouseEvent(chromedp.MouseMoved, x, y))
	want(0, true, "hover")
	away()
	want(0, false, "mouse left")

	// The pointer can cross from the "?" into the popover (over the gap)
	// without closing it, even when the popover scrolls.
	run(chromedp.MouseEvent(chromedp.MouseMoved, x, y))
	want(0, true, "hover before crossing")
	var card []float64
	run(browserEvaluate(`(() => { const t = document.querySelector('[data-help] .help-toggle').getBoundingClientRect(); const c = document.querySelector('[data-help] .help-card').getBoundingClientRect(); return [t.bottom, c.top, c.x + c.width / 2, c.top + 20]; })()`, &card))
	if card[1]-card[0] < 4 {
		t.Fatalf("expected a gap between ? and popover, got %v", card)
	}
	for yy := y; yy <= card[3]; yy += 2 {
		run(chromedp.MouseEvent(chromedp.MouseMoved, x, yy))
		want(0, true, fmt.Sprintf("crossing gap at y=%v", yy))
	}
	away()
	want(0, false, "left popover")

	// Hover-opened, then keyboard focus moves into the popover's link: it
	// stays visible after the pointer leaves, and closes once focus leaves.
	run(chromedp.MouseEvent(chromedp.MouseMoved, x, y))
	want(0, true, "hover before focusing inside")
	var focusedInside bool
	run(browserEvaluate(`(() => { const a = document.querySelector('[data-help] .help-pop a, [data-help] .help-pop button'); if (a) a.focus(); return !!a && document.activeElement === a; })()`, &focusedInside))
	if !focusedInside {
		t.Fatal("expected a focusable control inside the first popover")
	}
	away()
	want(0, true, "focus inside after pointer left")
	run(chromedp.Evaluate[chromedp.Void](`(() => { document.activeElement.blur(); document.body.focus(); return true })()`))
	want(0, false, "focus left popover")

	// Keyboard: Enter and Space on the focused "?" toggle the disclosure;
	// aria-controls points at a region; Esc closes and keeps focus on the "?".
	run(chromedp.Focus(chromedp.CSS(`[data-help] .help-toggle`)))
	want(0, false, "focus alone does not open")
	run(chromedp.KeyEvent(kb.Enter))
	want(0, true, "Enter")
	run(chromedp.KeyEvent(kb.Enter))
	want(0, false, "Enter again")
	run(chromedp.KeyEvent(" "))
	want(0, true, "Space")
	var sem struct{ Role, Controls, Labelled string }
	run(browserEvaluate(`(() => { const h = document.querySelector('[data-help]'); const p = h.querySelector('.help-pop'); return {Role: p.getAttribute('role'), Controls: h.querySelector('.help-toggle').getAttribute('aria-controls') === p.id ? 'ok' : 'bad', Labelled: document.getElementById(p.getAttribute('aria-labelledby'))?.textContent ? 'ok' : 'bad'}; })()`, &sem))
	if sem.Role != "region" || sem.Controls != "ok" || sem.Labelled != "ok" {
		t.Fatalf("popover semantics: %+v", sem)
	}
	// Tab moves into the open popover (the "Open larger" link), Shift+Tab
	// returns to the "?", and Tab past the end closes it.
	focusOn := func() string {
		var s string
		run(browserEvaluate(`(() => { const a = document.activeElement; return a.classList.contains('help-toggle') ? 'toggle' : a.tagName + ':' + a.textContent.trim(); })()`, &s))
		return s
	}
	run(chromedp.KeyEvent(kb.Tab))
	if got := focusOn(); got != "A:Open larger" {
		t.Fatalf("Tab from open ? should reach the Open larger link, got %q", got)
	}
	var inPop bool
	run(browserEvaluate(`document.activeElement.closest('[data-help]') === document.querySelector('[data-help]')`, &inPop))
	if !inPop {
		t.Fatal("Tab must stay inside the open help")
	}
	want(0, true, "focus inside popover keeps it open")
	run(chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(chromedp.ModifierShift)))
	if got := focusOn(); got != "toggle" {
		t.Fatalf("Shift+Tab should return to the ?, got %q", got)
	}
	run(chromedp.KeyEvent(kb.Tab))
	run(chromedp.KeyEvent(kb.Escape))
	want(0, false, "Esc inside popover")
	if got := focusOn(); got != "toggle" {
		t.Fatalf("Esc must return focus to the ?, got %q", got)
	}
	// Tab off the "?" while closed never enters the hidden popover.
	run(chromedp.KeyEvent(kb.Tab))
	run(browserEvaluate(`document.activeElement.closest('[data-help]') === document.querySelector('[data-help]')`, &inPop))
	if inPop {
		t.Fatal("hidden popover links must not be focusable")
	}
	want(0, false, "closed after tabbing away")
	run(chromedp.Focus(chromedp.CSS(`[data-help] .help-toggle`)))
	run(chromedp.KeyEvent(kb.Enter))
	want(0, true, "Enter reopen")
	run(chromedp.KeyEvent(kb.Escape))
	want(0, false, "Esc after Enter")
	var focused bool
	run(browserEvaluate(`document.activeElement.classList.contains('help-toggle')`, &focused))
	if !focused {
		t.Fatal("Esc must return focus to the ? button")
	}
	run(chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`))
	away()

	// Click/tap pins it open even after the pointer leaves; a second tap,
	// Esc or a click elsewhere closes it.
	run(chromedp.MouseClickXY(x, y))
	away()
	want(0, true, "tap pins")
	run(chromedp.MouseClickXY(x, y))
	away()
	run(chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`))
	want(0, false, "second tap")
	run(chromedp.MouseClickXY(x, y))
	away()
	want(0, true, "tap again")
	run(chromedp.KeyEvent(kb.Escape))
	want(0, false, "Esc after tap")
	run(chromedp.MouseClickXY(x, y))
	away()
	run(chromedp.MouseClickXY(4, 600))
	run(chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`))
	want(0, false, "outside click")

	// Screenshot every popover on the first step.
	shot := map[string]bool{}
	for n, k := range first {
		if shot[k] {
			continue
		}
		shot[k] = true
		x, y := center("#" + nthToggle(t, ctx, n))
		run(chromedp.MouseEvent(chromedp.MouseMoved, x, y))
		want(n, true, "hover "+k)
		shoot(n, "help-"+k)
		away()
	}

	// Later steps: the field "?" next to the token and the invite help.
	nav("main .actions button[type=submit]:last-of-type", "Paste your bot token")
	run(chromedp.SendKeys(chromedp.CSS("input[name=bot_token]"), "xoxb-synthetic"))
	run(chromedp.Poll[chromedp.Void](`document.querySelector('.field [data-help] .help-toggle[data-help-key=copy_bot_token]') !== null`))
	nav("main .actions button[type=submit]:last-of-type", "Add the app-level token")
	run(chromedp.Poll[chromedp.Void](`document.querySelector('.field [data-help] .help-toggle[data-help-key=app_token]') !== null`))
	nav(`button[value=skip]`, "Choose channels")
	for n, k := range keys() {
		if k == "invite_bot" && !shot[k] {
			shot[k] = true
			x, y := center("#" + nthToggle(t, ctx, n))
			run(chromedp.MouseEvent(chromedp.MouseMoved, x, y))
			want(n, true, "hover "+k)
			shoot(n, "help-"+k)
			away()
		}
	}
	if !shot["invite_bot"] {
		t.Fatal("channels step lacks invite help")
	}

	// Phone width: tap opens a bottom sheet that fits the screen.
	run(chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulateTouch))
	run(chromedp.Reload(), title("Choose channels"))
	run(chromedp.Click(chromedp.CSS(`[data-help] .help-toggle`)))
	want(0, true, "tap on phone")
	var sheet bool
	run(browserEvaluate(`(() => { const r = document.querySelector('[data-help] .help-pop').getBoundingClientRect(); return r.left >= 0 && r.right <= innerWidth && r.bottom <= innerHeight; })()`, &sheet))
	if !sheet {
		t.Fatal("phone popover must fit the screen")
	}
	shoot(0, "help-phone-invite_bot")

	var violations int
	run(browserEvaluate(`+(sessionStorage.getItem('csp') || 0)`, &violations))
	if violations != 0 {
		t.Fatalf("%d CSP violations reported", violations)
	}
}

// nthToggle gives the n-th "?" button an id and returns it.
func nthToggle(t *testing.T, ctx context.Context, n int) string {
	t.Helper()
	id := fmt.Sprintf("e2e-help-%d", n)
	if e := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.querySelectorAll('[data-help] .help-toggle')[%d].id = %q`, n, id))); e != nil {
		t.Fatal(e)
	}
	return id
}
