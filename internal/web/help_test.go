//go:build !noslack

package web_test

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/zalando/go-keyring"
)

// The wizard opens with the permission summary and puts a "?" next to every
// action done on Slack's own pages; images come from ChatKeeper itself.
func TestSetupHelpAndPermissions(t *testing.T) {
	keyring.MockInit()
	fake := slacktest.New(t)
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.yaml"), []byte("workspaces: []\n"), 0600)
	a, e := web.NewApp(web.Options{Home: home, Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch", HTTP: fake.Client()})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	server := httptest.NewServer(a)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	c := &wizardClient{t: t, base: server.URL, http: &http.Client{Jar: jar}}
	c.do("GET", "/login?token=synthetic-launch", nil)
	c.do("POST", "/setup/start", url.Values{"platform": {"slack"}})
	c.expect("Create your Slack app", "What ChatKeeper needs from Slack", "Archive threads", "Required", "Instant capture", "Delete other people's posts", "User Token Scopes", "connections:write", "emoji:read",
		`data-help-key="create_app"`, `data-help-key="install_app"`, `data-help-key="copy_bot_token"`, `src="/help/slack/create_app.png"`, `aria-describedby="help-create_app-`, "Paste a manifest")
	if !strings.Contains(c.body, `<details class="panel perms" open>`) {
		t.Fatal("permission summary must be open on the first step")
	}
	checkCSPSafe(t, c)
	c.do("POST", "/setup/step", nil)
	c.expect("Paste your bot token", `data-help-key="copy_bot_token"`, `data-help-key="bot_scopes"`, "xoxb-")
	if strings.Contains(c.body, "What ChatKeeper needs from Slack") {
		t.Fatal("permission summary only on the first step")
	}
	checkCSPSafe(t, c)
	c.do("GET", "/settings/", nil)
	if !strings.Contains(c.body, "What ChatKeeper needs from Slack") || strings.Contains(c.body, `<details class="panel perms" open>`) {
		t.Fatal("settings shows the collapsed permission summary")
	}

	res, e := http.Get(server.URL + "/help/slack/create_app.png")
	if e != nil {
		t.Fatal(e)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(string(b), "\x89PNG") || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("help image: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	for _, p := range []string{"/help/slack/missing.png", "/help/slack/../slack/create_app.png", "/help/slack/help/create_app.png", "/help/nope/create_app.png", "/help/slack/", "/help/slack/README.md", "/help/slack/illustrations/base.css"} {
		res, e := http.Get(server.URL + p)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Errorf("%s: want 404, got %d", p, res.StatusCode)
		}
	}
	res, _ = http.Post(server.URL+"/help/slack/create_app.png", "text/plain", nil)
	res.Body.Close()
	if res.StatusCode == 200 {
		t.Fatal("help assets are read-only")
	}
}

// checkCSPSafe: the strict CSP forbids inline styles and scripts, so the help
// markup must not use them and must not load anything cross-origin.
func checkCSPSafe(t *testing.T, c *wizardClient) {
	t.Helper()
	if !strings.Contains(c.header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatal("missing CSP")
	}
	for _, bad := range []string{` style="`, "<script>", " onclick=", ` src="http`} {
		if strings.Contains(c.body, bad) {
			t.Fatalf("CSP-unsafe markup %q", bad)
		}
	}
	if !strings.Contains(c.body, `<script src="/static/help.js" defer></script>`) {
		t.Fatal("help.js not loaded")
	}
}
