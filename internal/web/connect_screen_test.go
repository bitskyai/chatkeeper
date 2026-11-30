//go:build !noslack

package web_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/zalando/go-keyring"
)

const allUserScopes = "chat:write,users:read,channels:history,groups:history"
const allBotScopes = "channels:join,channels:history,channels:read,groups:history,groups:read,reactions:read,files:read,users:read,emoji:read,chat:write,reactions:write"

// connectFixture opens the Connect screen of a fresh install against the
// fake. admin and scopes shape what the fake says about the tokens.
type connectFixture struct {
	*wizardClient
	fake   *slacktest.Server
	admin  bool
	scopes string
	// userScopes are what the fake says a User OAuth Token may do.
	userScopes string
	// refused is a token Slack no longer accepts.
	refused string
}

func openConnect(t *testing.T) *connectFixture {
	t.Helper()
	return openConnectBehind(t, nil)
}

// openConnectBehind is openConnect with the app served through wrap.
func openConnectBehind(t *testing.T, wrap func(http.Handler) http.Handler) *connectFixture {
	t.Helper()
	keyring.MockInit()
	t.Setenv("HOME", t.TempDir())
	f := &connectFixture{fake: slacktest.New(t), admin: true, scopes: allBotScopes, userScopes: allUserScopes}
	f.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == f.refused {
			fmt.Fprint(w, `{"ok":false,"error":"token_revoked"}`)
			return
		}
		if strings.HasPrefix(token, "xoxp-") {
			w.Header().Set("X-OAuth-Scopes", f.userScopes)
			fmt.Fprint(w, `{"ok":true,"team":"Fixture","team_id":"TFIXTURE","user_id":"UOWNER"}`)
			return
		}
		w.Header().Set("X-OAuth-Scopes", f.scopes)
		fmt.Fprint(w, `{"ok":true,"team":"Fixture","team_id":"TFIXTURE","user_id":"UBOT","bot_id":"BFIXTURE"}`)
	}
	f.fake.Overrides["users.info"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"user":{"id":"UOWNER","name":"ana","real_name":"Ana","is_admin":%t}}`, f.admin)
	}
	a, err := web.NewApp(web.Options{Home: t.TempDir(), Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch", HTTP: f.fake.Client()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	var h http.Handler = a
	if wrap != nil {
		h = wrap(a)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	jar, _ := cookiejar.New(nil)
	f.wizardClient = &wizardClient{t: t, base: s.URL, http: &http.Client{Jar: jar}}
	f.do("GET", "/login?token=synthetic-launch", nil)
	f.expect("Connect Slack", "Step 1 of 3")
	return f
}

type pasteReply struct {
	Slot      string `json:"slot"`
	MovedFrom string `json:"moved_from"`
	Identity  string `json:"identity"`
	Problem   string `json:"problem"`
	Ready     bool   `json:"ready"`
	Report    string `json:"report"`
	Fields    []struct {
		Slot, State, Text, Note, Hint, Link string
		MovedFrom                           string `json:"moved_from"`
	} `json:"fields"`
}

func (f *connectFixture) paste(form url.Values) pasteReply {
	f.t.Helper()
	raw := f.do("POST", "/setup/paste", form)
	var out pasteReply
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		f.t.Fatal(err, raw)
	}
	for _, secret := range []string{"xoxb-synthetic", "xoxp-synthetic", "xapp-synthetic"} {
		if strings.Contains(raw, secret) {
			f.t.Fatal("a token came back in the answer")
		}
	}
	return out
}

func (r pasteReply) field(slot string) (out struct{ State, Text, Note, Hint, Link, MovedFrom string }) {
	for _, f := range r.Fields {
		if f.Slot == slot {
			return struct{ State, Text, Note, Hint, Link, MovedFrom string }{f.State, f.Text, f.Note, f.Hint, f.Link, f.MovedFrom}
		}
	}
	return out
}

// Screen 1 shows Slack's three token fields, in Slack's order, each with its
// reason and its own link, and none of the older names or jargon.
func TestConnectScreenMirrorsSlacksTokenFields(t *testing.T) {
	f := openConnect(t)
	screen := f.body[strings.Index(f.body, `class="panel connect"`):strings.Index(f.body, `class="connect-more"`)]
	last := -1
	for _, want := range []string{`for="token-cleanup_token">User OAuth Token</label>`, "Lets ChatKeeper delete threads you mark.", `for="token-bot_token">Bot User OAuth Token</label>`, "Lets ChatKeeper read and save threads.", `for="token-app_token">App-Level Token <span class="muted">· optional</span></label>`, "Makes ChatKeeper instant. Without it, it checks every 2 minutes.", "Continue →"} {
		at := strings.Index(screen, want)
		if at <= last {
			t.Fatalf("%q is missing or out of Slack's order", want)
		}
		last = at
	}
	if n := strings.Count(screen, "Where is this? ↗"); n != 3 {
		t.Fatalf("%d \"Where is this?\" links, want one per token", n)
	}
	for _, want := range []string{"Create Slack app ↗", "Open the token page ↗", `aria-label="Where is the App-Level Token?"`, "Where is the User OAuth Token?", "Generate Token and Scopes"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the screen lacks %q", want)
		}
	}
	// What a person reads: the help popovers are documentation and may name
	// Slack's own pages, and markup is not copy.
	lower := strings.ToLower(screen[:strings.Index(screen, "Continue →")])
	for strings.Contains(lower, `class="help-pop"`) {
		from := strings.Index(lower, `class="help-pop"`)
		to := strings.Index(lower[from:], "press esc to close")
		lower = lower[:from] + lower[from+to:]
	}
	lower = regexp.MustCompile(`<[^>]*>`).ReplaceAllString(lower, " ")
	for _, banned := range []string{"cleanup", "your token", "chatkeeper's token", "instant mode", "socket mode", "manifest", "plugin", "polling", "scope", "one click", "tokens stay the same", "textarea"} {
		if strings.Contains(lower, banned) {
			t.Errorf("the screen says %q", banned)
		}
	}
	for _, never := range []string{"one click", "tokens stay the same"} {
		if strings.Contains(strings.ToLower(f.body), never) {
			t.Errorf("the page promises %q", never)
		}
	}
}

// A token pasted into the wrong field moves to its own, and from then on
// every link opens this app's own page.
func TestConnectPasteMovesTheTokenAndDeepLinks(t *testing.T) {
	f := openConnect(t)
	if got := f.paste(nil); got.Ready || got.field("bot_token").Link != "https://api.slack.com/apps" || got.field("app_token").Text != "Add later" || got.field("cleanup_token").Text != "" {
		t.Fatalf("before any token: %+v", got)
	}
	got := f.paste(url.Values{"token": {"xoxb-synthetic"}, "field": {"cleanup_token"}})
	if got.Slot != "bot_token" || got.MovedFrom != "cleanup_token" || got.Identity != "ChatKeeper in Fixture" || got.Problem != "" || !got.Ready {
		t.Fatalf("%+v", got)
	}
	bot := got.field("bot_token")
	if bot.State != "ok" || bot.Text != "✓ ChatKeeper in Fixture" || bot.MovedFrom != "cleanup_token" || bot.Hint != "xoxb-…etic" {
		t.Fatalf("%+v", bot)
	}
	const base = "https://app.slack.com/app-settings/TFIXTURE/AFIXTURE/"
	// The OAuth page is live gate G3: until it passes, the list of apps.
	if bot.Link != "https://api.slack.com/apps" || got.field("cleanup_token").Link != "https://api.slack.com/apps" || got.field("app_token").Link != base+"general" {
		t.Fatalf("links: %+v", got.Fields)
	}
	// No User OAuth Token yet: said in words, and Continue still works.
	if user := got.field("cleanup_token"); user.State != "empty" || user.Text != "ChatKeeper can save threads but can't delete them: the User OAuth Token is missing." {
		t.Fatalf("%+v", user)
	}
	// Showing the screen again asks Slack nothing and says the move once.
	calls := f.fake.Calls("auth.test")
	if again := f.paste(nil); again.field("bot_token").Text != "✓ ChatKeeper in Fixture" || again.field("bot_token").MovedFrom != "" || !again.Ready {
		t.Fatalf("%+v", again)
	}
	if f.fake.Calls("auth.test") != calls {
		t.Fatal("showing the fields again asked Slack")
	}
	// A member's token works, and says what Slack will not let it do.
	f.admin = false
	got = f.paste(url.Values{"token": {"xoxp-synthetic"}, "field": {"cleanup_token"}})
	if user := got.field("cleanup_token"); got.Slot != "cleanup_token" || got.MovedFrom != "" || user.Text != "✓ You (Ana) · not an admin" || !strings.HasPrefix(user.Note, "You're not a Slack admin, so Slack only lets ChatKeeper delete your own messages.") {
		t.Fatalf("%+v", got)
	}
	f.do("POST", "/setup/step", url.Values{"action": {"continue"}})
	f.expect("Your rule", "Step 2 of 3")
}

// Two or three tokens pasted at once fill all fields; something that is not
// a token is said in words and changes nothing.
func TestConnectPasteFillsEveryFieldAtOnce(t *testing.T) {
	f := openConnect(t)
	if got := f.paste(url.Values{"token": {"hello there"}, "field": {"bot_token"}}); got.Slot != "bot_token" || !strings.Contains(got.Problem, "doesn't look like one of these tokens") || got.Ready {
		t.Fatalf("%+v", got)
	}
	started := time.Now()
	got := f.paste(url.Values{"token": {"User OAuth Token\nxoxp-synthetic\nBot User OAuth Token\nxoxb-synthetic\nxapp-synthetic"}, "field": {"app_token"}})
	if time.Since(started) > 3300*time.Millisecond {
		t.Fatal("the fields took more than three seconds to answer")
	}
	for slot, want := range map[string]string{"cleanup_token": "✓ You (Ana) · admin", "bot_token": "✓ ChatKeeper in Fixture", "app_token": "✓ Instant"} {
		if got.field(slot).State != "ok" || got.field(slot).Text != want {
			t.Errorf("%s: %+v", slot, got.field(slot))
		}
	}
	if !got.Ready || got.Slot != "cleanup_token" || got.MovedFrom != "app_token" {
		t.Fatalf("%+v", got)
	}
	// A token Slack refuses is not kept, and the field says what to do.
	f.refused = "xoxp-synthetic-revoked"
	got = f.paste(url.Values{"token": {f.refused}, "field": {"cleanup_token"}})
	if user := got.field("cleanup_token"); user.State != "problem" || !strings.Contains(user.Text, "Slack didn't accept this token. Copy the User OAuth Token again") || !got.Ready {
		t.Fatalf("%+v", got)
	}
}

// An app that lacks something ChatKeeper asks for is told exactly which
// line to add; Check again then looks, and says one of three things.
func TestConnectUpdatePanelAndCheckAgain(t *testing.T) {
	f := openConnect(t)
	f.scopes = strings.ReplaceAll(allBotScopes, ",reactions:write", "")
	f.paste(url.Values{"token": {"xoxb-synthetic-panel"}})
	report := f.paste(url.Values{"report": {"1"}, "refresh": {"1"}}).Report
	for _, want := range []string{"Your app in Slack is missing something ChatKeeper asks for", "Update the ChatKeeper app", "Open App Manifest ↗", "Under oauth_config → scopes → bot, add:", "<code>      - reactions:write</code>", "Save Changes", "Open Install App ↗", "Check again", "Replace tokens", `href="https://api.slack.com/apps"`} {
		if !strings.Contains(report, want) {
			t.Errorf("the panel lacks %q", want)
		}
	}
	if n := strings.Count(report, `class="app-update-line"`); n != 1 {
		t.Fatalf("the panel shows %d lines to add, want exactly the one that is missing:\n%s", n, report)
	}
	shown := regexp.MustCompile(`(?s)<pre[^>]* hidden>.*?</pre>`).ReplaceAllString(report, "")
	for _, never := range []string{"one click", "tokens stay the same", "channels:history"} {
		if strings.Contains(strings.ToLower(shown), never) {
			t.Errorf("the panel says %q", never)
		}
	}
	check := func() (out struct {
		Done     bool
		Sentence string
		Retoken  []string
	}) {
		t.Helper()
		raw := f.do("POST", "/api/app-update/check", url.Values{"workspace": {"~setup"}, "want": {"plan"}})
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err, raw)
		}
		return out
	}
	// Still missing.
	if got := check(); got.Done || got.Sentence != "Slack still doesn't list it. Did you click Save Changes before reinstalling?" || len(got.Retoken) != 0 {
		t.Fatalf("%+v", got)
	}
	// Slack refuses the token after the reinstall: paste the new one.
	f.refused = "xoxb-synthetic-panel"
	if got := check(); got.Done || got.Sentence != "Slack issued a new token. Paste it here." || len(got.Retoken) != 1 || got.Retoken[0] != "bot_token" {
		t.Fatalf("%+v", got)
	}
	// The line was added and the app reinstalled.
	f.refused, f.scopes = "", allBotScopes
	if got := check(); !got.Done || got.Sentence != "✓ The app has everything ChatKeeper asks for." {
		t.Fatalf("%+v", got)
	}
	if again := f.paste(url.Values{"report": {"1"}}).Report; strings.Contains(again, "Update the ChatKeeper app") {
		t.Fatal("the panel stays after the app has everything")
	}
}

// A User OAuth Token whose app lacks a permission is kept, pending: the
// update panel lists exactly the line its app is missing, the token is not
// one in use, and Check again takes it up once the app has the permission.
func TestConnectKeepsAUserTokenWithMissingPermissionsPending(t *testing.T) {
	f := openConnect(t)
	f.userScopes = strings.ReplaceAll(allUserScopes, ",groups:history", "")
	f.paste(url.Values{"token": {"xoxb-synthetic-pending"}})
	got := f.paste(url.Values{"token": {"xoxp-synthetic-pending"}, "field": {"cleanup_token"}})
	user := got.field("cleanup_token")
	if user.State != "pending" || user.Hint != "xoxp-…ding" || user.Text != "This token can't delete yet: the Slack app is missing permissions. Update the app below, then click Check again." {
		t.Fatalf("%+v", user)
	}
	if !got.Ready || got.Problem != user.Text || got.Identity != "" {
		t.Fatalf("a pending token is not a working one, and does not stop Continue: %+v", got)
	}
	report := f.paste(url.Values{"report": {"1"}, "refresh": {"1"}}).Report
	for _, want := range []string{"Your app in Slack is missing something ChatKeeper asks for", "Under oauth_config → scopes → user, add:", "<code>      - groups:history</code>"} {
		if !strings.Contains(report, want) {
			t.Errorf("the panel lacks %q:\n%s", want, report)
		}
	}
	if n := strings.Count(report, `class="app-update-line"`); n != 1 {
		t.Fatalf("the panel shows %d lines to add, want exactly the one that is missing:\n%s", n, report)
	}
	// Not in use: nothing here says the token can delete.
	if strings.Contains(report, "You (Ana)") {
		t.Fatalf("the report treats the pending token as working:\n%s", report)
	}
	// Showing the screen again keeps it, and asks Slack nothing.
	calls := f.fake.Calls("auth.test")
	if again := f.paste(nil).field("cleanup_token"); again.State != "pending" || again.Text != user.Text {
		t.Fatalf("%+v", again)
	}
	if f.fake.Calls("auth.test") != calls {
		t.Fatal("showing the fields again asked Slack")
	}
	check := func() (out struct {
		Done     bool
		Sentence string
		Retoken  []string
	}) {
		t.Helper()
		raw := f.do("POST", "/api/app-update/check", url.Values{"workspace": {"~setup"}})
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err, raw)
		}
		return out
	}
	// Still missing: still pending.
	if got := check(); got.Done || got.Sentence != "Slack still doesn't list it. Did you click Save Changes before reinstalling?" || len(got.Retoken) != 0 {
		t.Fatalf("%+v", got)
	}
	if again := f.paste(nil).field("cleanup_token"); again.State != "pending" {
		t.Fatalf("%+v", again)
	}
	// The line was added and the app reinstalled: the token is taken up.
	f.userScopes = allUserScopes
	if got := check(); !got.Done || got.Sentence != "✓ The app has everything ChatKeeper asks for." {
		t.Fatalf("%+v", got)
	}
	after := f.paste(url.Values{"report": {"1"}, "refresh": {"1"}})
	if user := after.field("cleanup_token"); user.State != "ok" || user.Text != "✓ You (Ana) · admin" {
		t.Fatalf("%+v", user)
	}
	if strings.Contains(after.Report, "Update the ChatKeeper app") {
		t.Fatal("the panel stays after the app has everything")
	}
}

// A pending token Slack refuses after the reinstall is dropped and asked for
// again; one pasted over a pending token replaces it.
func TestConnectPendingUserTokenRefusedOrReplaced(t *testing.T) {
	f := openConnect(t)
	f.userScopes = "chat:write,users:read"
	f.paste(url.Values{"token": {"xoxb-synthetic-pending xoxp-synthetic-first"}})
	if user := f.paste(nil).field("cleanup_token"); user.State != "pending" {
		t.Fatalf("%+v", user)
	}
	f.refused = "xoxp-synthetic-first"
	var out struct {
		Sentence string
		Retoken  []string
	}
	raw := f.do("POST", "/api/app-update/check", url.Values{"workspace": {"~setup"}})
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out.Sentence != "Slack issued a new token. Paste it here." || len(out.Retoken) != 1 || out.Retoken[0] != "cleanup_token" {
		t.Fatal(err, raw)
	}
	if user := f.paste(nil).field("cleanup_token"); user.State != "problem" || user.Hint != "" {
		t.Fatalf("a refused token is still kept: %+v", user)
	}
	if report := f.paste(url.Values{"report": {"1"}}).Report; strings.Contains(report, "scopes → user") {
		t.Fatalf("the panel still reads the dropped token:\n%s", report)
	}
	f.userScopes = allUserScopes
	if user := f.paste(url.Values{"token": {"xoxp-synthetic-second"}}).field("cleanup_token"); user.State != "ok" || user.Hint != "xoxp-…cond" {
		t.Fatalf("%+v", user)
	}
	f.do("POST", "/setup/step", url.Values{"action": {"continue"}})
	f.expect("Your rule", "Step 2 of 3")
}

// A pending token is not one in use: Continue checks the tokens in use, and
// would stop on a User OAuth Token that cannot delete.
func TestConnectContinuesWithoutThePendingToken(t *testing.T) {
	f := openConnect(t)
	f.userScopes = "chat:write"
	f.paste(url.Values{"token": {"xoxb-synthetic-pending xoxp-synthetic-pending"}})
	if user := f.paste(nil).field("cleanup_token"); user.State != "pending" {
		t.Fatalf("%+v", user)
	}
	f.do("POST", "/setup/step", url.Values{"action": {"continue"}})
	f.expect("Your rule", "Step 2 of 3")
}
