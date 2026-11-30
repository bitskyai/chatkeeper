//go:build !noslack && !windows

package web_test

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestBrowserConnectContinueWaitsForTheReport: Continue stays off until the
// "what works here" block for the pasted token has arrived; when the block
// is slow the page says so in plain words and lets the person go on.
func TestBrowserConnectContinueWaitsForTheReport(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1")
	}
	var delay atomic.Int64
	f := openConnectBehind(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/setup/paste" && r.FormValue("refresh") != "" {
				time.Sleep(time.Duration(delay.Load()))
			}
			next.ServeHTTP(w, r)
		})
	})
	alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox)...)
	defer cancel()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if e := chromedp.Do(ctx, actions...); e != nil {
			t.Fatal(e)
		}
	}
	const button = `document.querySelector('button[value="continue"]')`
	const waitLine = `!!document.querySelector('[data-connect-report] [data-report-slow]')`
	eval := func(expr string) chromedp.Action[chromedp.Void] { return browserEvaluate(expr, new(any)) }
	until := func(expr string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](expr, chromedp.WithPollingInterval(20*time.Millisecond))
	}
	paste := func(slot, token string) chromedp.Action[chromedp.Void] {
		return eval(`(()=>{const i=document.querySelector('[data-slot="` + slot + `"] input');i.value=` + strconv.Quote(token) + `;i.dispatchEvent(new Event('input',{bubbles:true}));return true})()`)
	}
	status := func(slot, text string) chromedp.Action[chromedp.Void] {
		return until(`document.querySelector('[data-slot="` + slot + `"] [data-slot-status]').textContent.includes(` + strconv.Quote(text) + `)`)
	}
	var disabled, line bool
	run(chromedp.Navigate(f.base+"/login?token=synthetic-launch"), chromedp.WaitVisible(`[data-slot="bot_token"] input`))
	run(browserEvaluate(button+`.disabled`, &disabled))
	if !disabled {
		t.Fatal("Continue is on before any token")
	}

	// The token is accepted at once; its block takes a while. Continue waits.
	delay.Store(int64(1500 * time.Millisecond))
	run(paste("bot_token", "xoxb-synthetic-gate"), status("bot_token", "ChatKeeper in Fixture"), browserEvaluate(button+`.disabled`, &disabled))
	if !disabled {
		t.Fatal("Continue is on before the report for the pasted token arrived")
	}
	run(until(`!`+button+`.disabled`), browserEvaluate(waitLine, &line))
	if line {
		t.Fatal("a report that arrived in time is called slow")
	}

	// A block slower than the wait: plain words, and Continue works.
	delay.Store(int64(4 * time.Second))
	run(eval(`document.querySelector('[data-tokens]').dataset.reportWait='1500'`))
	run(paste("cleanup_token", "xoxp-synthetic-gate"), status("cleanup_token", "You (Ana)"), browserEvaluate(button+`.disabled`, &disabled))
	if !disabled {
		t.Fatal("Continue is on before the report or the wait")
	}
	var text string
	run(until(waitLine), browserEvaluate(button+`.disabled`, &disabled), browserEvaluate(`document.querySelector('[data-report-slow]').textContent`, &text))
	if disabled || text != "Still checking… you can continue" {
		t.Fatalf("after the wait: disabled=%v, text %q", disabled, text)
	}
	// The block arrives after all: the line goes, Continue stays on.
	run(until(`!`+waitLine), browserEvaluate(button+`.disabled`, &disabled))
	if disabled {
		t.Fatal("Continue went off when the late report arrived")
	}
}
