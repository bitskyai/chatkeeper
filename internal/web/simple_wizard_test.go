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
	c.expect("Connect Slack", `data-flow="simple"`)
	c.do("POST", "/setup/step", url.Values{"bot_token": {"xoxb-synthetic"}, "action": {"continue"}})
	c.expect("Your rule", "More options", "Without your token", "Save only", `value="fixture"`)
	c.do("POST", "/setup/step", url.Values{"after_archive": {"keep"}, "channel_mode": {"pick"}, "channels": {"CFIXTURE"}, "minutes": {"2"}})
	c.expect("Your rule", `<option value="pick" selected>`, "Choose a listed number of minutes.")
	c.do("POST", "/setup/step", url.Values{"after_archive": {"keep"}, "channels": {"auto"}, "reactions": {"file_cabinet"}, "save_file": {"on"}, "notify": {"on"}})
	c.expect("Try it", "Post a test thread", "Done", `data-flow="simple"`)
	if strings.Contains(c.body, "Connection ready") {
		t.Fatal("legacy page")
	}
	c.do("POST", "/setup/finish", nil)
	c.expect("Your threads, kept safe", `data-flow="legacy"`)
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
	c.expect("Your threads, kept safe", `data-flow="legacy"`)
	c.do("GET", "/setup/", nil)
	c.expect("Connect Slack", `data-flow="simple"`)
}
