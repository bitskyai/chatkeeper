//go:build !noslack

package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/config"
	_ "github.com/bitskyai/chatkeeper/internal/plugins/all"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/chromedp/chromedp"
	"github.com/zalando/go-keyring"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserWizard(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1")
	}
	keyring.MockInit()
	for _, mode := range []string{"desktop", "server"} {
		t.Run(mode, func(t *testing.T) {
			fake := slacktest.New(t)
			fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
				user := "UBOT"
				scopes := "channels:history,channels:read,channels:join,groups:history,groups:read,reactions:read,reactions:write,files:read,users:read,emoji:read,chat:write"
				if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xoxp-") {
					user = "UOWNER"
					scopes = "chat:write,users:read,channels:history,groups:history"
				}
				if r.Header.Get("Authorization") == "Bearer xoxb-invalid" {
					fmt.Fprint(w, `{"ok":false,"error":"invalid_auth"}`)
					return
				}
				w.Header().Set("X-OAuth-Scopes", scopes)
				fmt.Fprintf(w, `{"ok":true,"team":"Fixture","team_id":"TFIXTURE","user_id":%q,"bot_id":"BFIXTURE"}`, user)
			}
			fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"ok":true,"user":{"id":%q,"name":"fixture","is_admin":true}}`, r.URL.Query().Get("user"))
			}
			var deletes atomic.Int32
			var marked, rootDeleted, replyDeleted atomic.Bool
			root := func() map[string]any {
				m := map[string]any{"ts": "100.000001", "user": "UOWNER", "text": "ChatKeeper test thread", "reply_count": 1}
				if replyDeleted.Load() {
					m["reply_count"] = 0
				}
				if marked.Load() {
					m["reactions"] = []any{map[string]any{"name": "file_cabinet", "count": 1, "users": []string{"UOWNER"}}}
				}
				return m
			}
			reply := map[string]any{"ts": "101.000001", "thread_ts": "100.000001", "user": "UAUTHOR", "text": "Synthetic reply"}
			fake.Overrides["conversations.history"] = func(w http.ResponseWriter, r *http.Request) {
				messages := []any{}
				if !rootDeleted.Load() {
					messages = append(messages, root())
				}
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": messages})
			}
			fake.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
				if rootDeleted.Load() {
					fmt.Fprint(w, `{"ok":false,"error":"thread_not_found"}`)
					return
				}
				messages := []any{root()}
				if !replyDeleted.Load() && r.URL.Query().Get("limit") != "1" {
					messages = append(messages, reply)
				}
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": messages})
			}
			fake.Overrides["reactions.get"] = func(w http.ResponseWriter, r *http.Request) {
				if rootDeleted.Load() {
					fmt.Fprint(w, `{"ok":false,"error":"message_not_found"}`)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "message", "channel": "CFIXTURE", "message": root()})
			}
			fake.Overrides["chat.delete"] = func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				ts := r.FormValue("ts")
				if ts == "100.000001" {
					rootDeleted.Store(true)
				} else if ts == "101.000001" {
					replyDeleted.Store(true)
				} else {
					t.Errorf("unexpected deleted message %q", ts)
				}
				deletes.Add(1)
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": r.FormValue("channel"), "ts": ts})
			}

			home := t.TempDir()
			t.Setenv("HOME", home)
			a, err := web.NewApp(web.Options{Home: home, Mode: mode, Host: "127.0.0.1", LaunchToken: "synthetic-launch", AdminPassword: "synthetic-password", HTTP: fake.Client()})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			server := httptest.NewServer(a)
			defer server.Close()
			alloc, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.WindowSize(1280, 900))...)
			defer cancel()
			ctx, cancel := chromedp.NewContext(alloc)
			defer cancel()
			ctx, cancel = context.WithTimeout(ctx, 120*time.Second)
			defer cancel()
			run := func(actions ...chromedp.Action[chromedp.Void]) {
				t.Helper()
				if err := chromedp.Do(ctx, actions...); err != nil {
					var body string
					_ = chromedp.Do(ctx, browserCapture(&body, chromedp.Text("main")))
					t.Fatalf("%v: %s", err, body)
				}
			}
			has := func(text string) chromedp.Action[chromedp.Void] {
				return chromedp.Poll[chromedp.Void](fmt.Sprintf("document.body.innerText.includes(%q)", text), chromedp.WithPollingTimeout(90*time.Second))
			}
			title := func(text string) chromedp.Action[chromedp.Void] {
				return chromedp.Poll[chromedp.Void](fmt.Sprintf("document.querySelector('h1')?.textContent === %q", text))
			}
			click := func(sel string) {
				t.Helper()
				if _, err := chromedp.RunResponse(ctx, chromedp.Click(chromedp.CSS(sel))); err != nil {
					t.Fatal(err)
				}
			}
			shot := func(name string) {
				t.Helper()
				dir := os.Getenv("CHATKEEPER_E2E_ARTIFACTS")
				if dir == "" {
					return
				}
				dir = filepath.Join(dir, "three-screen-wizard")
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				var b []byte
				run(browserCapture(&b, chromedp.FullScreenshot(90)))
				if err := os.WriteFile(filepath.Join(dir, mode+"-"+name+".jpg"), b, 0644); err != nil {
					t.Fatal(err)
				}
			}
			clean := func() {
				t.Helper()
				var text string
				run(browserCapture(&text, chromedp.Text("body")))
				// "Workflow" is on the page once, as the navigation's link.
				nav := regexp.MustCompile(`Home\s*Workflow\s*Saved threads\s*Activity\s*Settings`)
				if !nav.MatchString(text) {
					t.Fatalf("wizard has no navigation: %s", text)
				}
				text = nav.ReplaceAllString(text, "")
				for _, word := range []string{"cleanup", "approval", "workflow", "source", "trigger", "TFIXTURE", "CFIXTURE", "UOWNER", "channels:history"} {
					if strings.Contains(strings.ToLower(text), strings.ToLower(word)) {
						t.Fatalf("wizard exposes %q", word)
					}
				}
				run(chromedp.Poll[chromedp.Void](`document.documentElement.dataset.flow === 'simple'`))
			}
			if mode == "desktop" {
				run(chromedp.Navigate(a.LaunchURL(server.URL)))
			} else {
				run(chromedp.Navigate(server.URL+"/login"), chromedp.SendKeys("input[name=password]", "synthetic-password"))
				click("main button[type=submit]")
			}
			run(title("Connect Slack"))
			clean()
			shot("1-connect")
			// Any field takes any token: both go into the first field.
			paste := func(value string) {
				run(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.querySelector('#token-cleanup_token').value=%q;document.querySelector('#token-cleanup_token').dispatchEvent(new Event('input',{bubbles:true}))`, value)))
			}
			paste("not a token")
			run(has("doesn't look like one of these tokens"))
			paste("xoxb-synthetic")
			run(has("✓ ChatKeeper in"))
			run(has("Moved to Bot User OAuth Token."))
			paste("xoxp-synthetic")
			run(has("✓ You ("))
			shot("1-connect-tokens")
			click(`button[value=continue]`)
			run(title("Your rule"))
			clean()
			shot("2-rule")
			// The emoji picker's button is as wide as the emoji it names.
			pickerFits := func(where string) {
				t.Helper()
				var wide float64
				run(browserEvaluate(`document.querySelector('.wf [data-emoji-picker] [data-ep-open]').getBoundingClientRect().width`, &wide))
				if wide < 30 || wide > 240 {
					t.Errorf("%s: emoji picker is %.0fpx wide", where, wide)
				}
			}
			pickerFits("desktop")
			if mode == "desktop" {
				run(chromedp.EmulateViewport(390, 844))
				pickerFits("narrow")
				var overflow bool
				run(browserEvaluate(`document.documentElement.scrollWidth > innerWidth + 1`, &overflow))
				if overflow {
					t.Fatal("rule overflows narrow screen")
				}
				shot("2-rule-narrow")
				run(chromedp.EmulateViewport(1280, 900))
			}
			run(chromedp.Poll[chromedp.Void](`document.querySelector('[name=workspace]').value === 'fixture' && document.querySelector('[name=save_file]').checked && document.querySelector('[name=notify]').checked && document.querySelector('[name=minutes]').value === '1'`))
			click(`button[value=delete]`)
			run(title("Try it"))
			clean()
			shot("3-try")
			waitRunning(t, a)
			// Wait for the initial baseline to finish before adding a new reaction.
			a.Manager.CheckNow(context.Background(), "fixture")
			click(`form[action="/setup/post-test"] button`)
			run(has("Test thread posted"))
			if len(fake.Posts()) < 2 {
				t.Fatal("test thread not posted")
			}
			marked.Store(true)
			run(has("Saved ✓"), has("Deleting in"))
			clean()
			shot("4-saved")
			run(has("Deleted ✓"))
			clean()
			shot("5-deleted")
			click(`#simple-try article a`)
			run(has("ChatKeeper test thread"), has("Synthetic reply"))
			shot("5-saved-copy")
			run(chromedp.Navigate(server.URL+"/setup/step"), title("Try it"))
			if deletes.Load() != 2 || !rootDeleted.Load() || !replyDeleted.Load() {
				t.Fatalf("want two deleted messages, got %d", deletes.Load())
			}
			click(`form[action="/setup/finish"] button`)
			run(title("Your threads, kept safe"))
			shot("6-dashboard")
			run(chromedp.Poll[chromedp.Void](`document.documentElement.dataset.flow === 'simple'`))
			cfg, err := config.Load(filepath.Join(home, "config.yaml"), false)
			if err != nil || len(cfg.Workspaces) != 1 {
				t.Fatal(err)
			}
			ws := cfg.Workspaces[0].Workspace
			if !ws.Workflow.Delete.Enabled || ws.Workflow.Delete.Undo != time.Minute || !ws.Workflow.SaveFile.Enabled || !ws.Workflow.Notify.Enabled || ws.Trigger.Who != "owner" {
				t.Fatalf("defaults: %+v", ws)
			}
			run(chromedp.Navigate(server.URL+"/"), title("Your threads, kept safe"))
		})
	}
}
