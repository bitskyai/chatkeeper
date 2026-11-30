//go:build !noslack

package web_test

import (
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/zalando/go-keyring"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSimpleWizardThreeScreens(t *testing.T) {
	keyring.MockInit()
	t.Setenv("HOME", t.TempDir())
	fake := slacktest.New(t)
	a, err := web.NewApp(web.Options{Home: t.TempDir(), Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch", HTTP: fake.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	s := httptest.NewServer(a)
	defer s.Close()
	jar, _ := cookiejar.New(nil)
	c := &wizardClient{t: t, base: s.URL, http: &http.Client{Jar: jar}}
	c.do("GET", "/login?token=synthetic-launch", nil)
	c.expect("Connect Slack", `data-flow="simple"`, "Create ChatKeeper in Slack", "<summary>Having trouble?</summary>", "Request to install")
	// Screen 1 is two short sentences; fallbacks live under Having trouble?.
	intro := c.body[strings.Index(c.body, "<h1>"):strings.Index(c.body, `class="panel connect"`)]
	if strings.Contains(intro, "Request to install") || strings.Contains(intro, "manifest") || strings.Count(intro, ". ")+strings.Count(intro, ".\n") > 2 {
		t.Fatalf("screen 1 intro is not two short sentences: %s", intro)
	}
	c.do("POST", "/setup/step", url.Values{"bot_token": {"xoxb-synthetic"}, "action": {"continue"}})
	c.expect("Your rule", "Starts when", "Name and folder", "Without your token", "Save only", "and leaves it in Slack", "Paste it now", `value="fixture"`, "your ChatKeeper folder")
	if strings.Contains(c.body, "deletes it from") || strings.Contains(c.body, `name="minutes"`) {
		t.Fatal("no-user-token rule sentence still promises deletion")
	}
	if strings.Contains(c.body, "minute(s)") || strings.Contains(c.body, `">`+filepath.Join(os.Getenv("HOME"), "ChatKeeper")) {
		t.Fatal("rule sentence shows minute(s) or a raw folder path")
	}
	// The logo and Dashboard links resume setup rather than restarting it.
	c.do("GET", "/", nil)
	c.expect("Your rule", "Step 2 of 3")
	c.do("POST", "/setup/step", url.Values{"after_archive": {"keep"}, "channel_mode": {"pick"}, "channels": {"CFIXTURE"}, "minutes": {"2"}})
	c.expect("Your rule", `name="channel_mode" value="pick" checked`, "Choose a listed number of minutes.")
	c.do("POST", "/setup/step", url.Values{"after_archive": {"keep"}, "channels": {"auto"}, "reactions": {"file_cabinet"}, "save_file": {"on"}, "notify": {"on"}})
	c.expect("Try it", "Post a test thread", "Finish", `data-flow="simple"`)
	if strings.Contains(c.body, "Connection ready") {
		t.Fatal("legacy page")
	}
	c.do("POST", "/setup/finish", nil)
	c.expect("Your threads, kept safe", `data-flow="simple"`, "Edit rule")
	c.do("GET", "/", nil)
	c.expect("Your threads, kept safe")
}

func TestExistingBrokenConfigStaysOnDashboard(t *testing.T) {
	keyring.MockInit()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("workspaces: invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := web.NewApp(web.Options{Home: home, Mode: "desktop", Host: "127.0.0.1", LaunchToken: "synthetic-launch"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	s := httptest.NewServer(a)
	defer s.Close()
	jar, _ := cookiejar.New(nil)
	c := &wizardClient{t: t, base: s.URL, http: &http.Client{Jar: jar}}
	c.do("GET", "/login?token=synthetic-launch", nil)
	c.expect("Your threads, kept safe", `data-flow="simple"`, "could not load its settings")
	c.do("GET", "/setup/", nil)
	c.expect("Connect Slack", `data-flow="simple"`)
}
