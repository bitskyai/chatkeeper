//go:build !noslack && !windows

package web

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// A saved app token the platform stops accepting is a problem on Home and
// Rules, with the reason and a link to the paste box.
func TestRefusedAppTokenIsAProblem(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	fix := regexp.MustCompile(`<a class="button small" href="/settings/connect\?step=app_token(&amp;|&)workspace=fixture">Paste app token</a>`)
	for _, path := range []string{"/", "/workflow?workspace=fixture"} {
		if page := body(t, do("GET", path, nil)); strings.Contains(page, "Paste app token") || strings.Contains(page, "app token (xapp-)") {
			t.Fatalf("%s names the app token while connected: %s", path, visible(page))
		}
	}
	f.fake.RefuseSocket("invalid_auth")
	f.fake.Disconnect()
	const want = "This app token no longer works. Create a new one in Basic Information."
	deadline := time.Now().Add(15 * time.Second)
	page := ""
	for time.Now().Before(deadline) {
		if page = body(t, do("GET", "/", nil)); strings.Contains(page, want) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !fix.MatchString(page) {
		t.Fatalf("dashboard does not link to the paste box: %s", visible(page))
	}
	for _, s := range []string{want, "Needs attention", `target="_blank"`} {
		if !strings.Contains(page, s) {
			t.Fatalf("dashboard lacks %q: %s", s, visible(page))
		}
	}
	if strings.Contains(page, "Working · instant") {
		t.Fatal("dashboard still says Working · instant")
	}
	page = body(t, do("GET", "/workflow?workspace=fixture", nil))
	if !strings.Contains(page, want) || !fix.MatchString(page) {
		t.Fatalf("Rules lacks %q or its link: %s", want, visible(page))
	}
	f.fake.RefuseSocket("")
	deadline = time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		if page = body(t, do("GET", "/", nil)); !strings.Contains(page, want) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if strings.Contains(page, want) || !strings.Contains(page, "Working · instant") {
		t.Fatalf("problem stays after the connection opens: %s", visible(page))
	}
}

// A refusal a new token cannot fix links to the platform's settings only,
// and an unknown code is shown in small print, never as the sentence.
func TestLiveProblemWithoutPaste(t *testing.T) {
	f, do, _ := newRulesFixture(t)
	for _, c := range []struct{ code, want, small string }{
		{"socket_mode_disabled", "Turn on Socket Mode in your Slack app settings.", ""},
		{"something_new", "Slack would not open the live connection.", "<small>Error code: something_new</small>"},
	} {
		f.fake.RefuseSocket(c.code)
		f.fake.Disconnect()
		deadline := time.Now().Add(15 * time.Second)
		page := ""
		for time.Now().Before(deadline) {
			if page = body(t, do("GET", "/", nil)); strings.Contains(page, c.want) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !strings.Contains(page, c.want) || !strings.Contains(page, c.small) {
			t.Fatalf("%s: dashboard lacks %q or %q: %s", c.code, c.want, c.small, visible(page))
		}
		if strings.Contains(page, "Paste app token") {
			t.Fatalf("%s: paste box offered though a new token does not fix it", c.code)
		}
		if !strings.Contains(page, "Open Socket Mode ↗") && !strings.Contains(page, "Open your Slack apps ↗") {
			t.Fatalf("%s: no link to the app settings: %s", c.code, visible(page))
		}
	}
}
