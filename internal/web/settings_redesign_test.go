//go:build !noslack && !windows

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSettingsDesktopSimpleSections(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	w := send("GET", "/settings/", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	s := w.Body.String()
	for _, want := range []string{"connection", "Change tokens", "Folder", "Change folder", "Advanced"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []string{`action="/settings/credentials"`, `action="/settings/password"`, ">Sign out<", "What ChatKeeper needs", "<h2>Plugins</h2>"} {
		if strings.Contains(s, bad) {
			t.Errorf("rendered %q", bad)
		}
	}
	csrf := csrfOf(t, s)
	for _, method := range []string{"GET", "POST"} {
		if got := send(method, "/settings/password", url.Values{"csrf": {csrf}, "password": {"synthetic-new-password"}}); got.Code != 404 {
			t.Errorf("%s password = %d", method, got.Code)
		}
	}
}

func TestSettingsServerPasswordRotation(t *testing.T) {
	a, e := NewApp(Options{Home: t.TempDir(), Mode: "server", Host: "127.0.0.1", SetupCode: "synthetic-code"})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	request := func(method, path string, v url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}
	boot := request("POST", "/bootstrap", url.Values{"code": {"synthetic-code"}, "password": {"synthetic-old-password"}}, nil)
	if boot.Code != 303 {
		t.Fatal(boot.Code, boot.Body.String())
	}
	c1 := boot.Result().Cookies()[0]
	login := request("POST", "/login", url.Values{"password": {"synthetic-old-password"}}, nil)
	c2 := login.Result().Cookies()[0]
	settings := request("GET", "/settings/", nil, c1)
	if !strings.Contains(settings.Body.String(), `action="/settings/password"`) {
		t.Fatal("no server password form")
	}
	csrf := csrfOf(t, settings.Body.String())
	changed := request("POST", "/settings/password", url.Values{"csrf": {csrf}, "password": {"synthetic-new-password"}}, c1)
	if changed.Code != 303 {
		t.Fatal(changed.Code, changed.Body.String())
	}
	for _, c := range []*http.Cookie{c1, c2} {
		if got := request("GET", "/settings/", nil, c); got.Code != 401 {
			t.Fatal("session survived rotation", got.Code)
		}
	}
	if got := request("POST", "/login", url.Values{"password": {"synthetic-old-password"}}, nil); got.Code != 401 {
		t.Fatal("old password accepted", got.Code)
	}
	if got := request("POST", "/login", url.Values{"password": {"synthetic-new-password"}}, nil); got.Code != 303 {
		t.Fatal("new password refused", got.Code)
	}
}

func TestSettingsPluginListOnlyWithMultipleUsablePlugins(t *testing.T) {
	for _, tc := range []struct {
		cards []card
		want  bool
	}{{[]card{{Name: "Only", Ready: true}}, false}, {[]card{{Name: "Only", Ready: true}, {Name: "Second", Ready: true}}, true}} {
		var out strings.Builder
		pg := settingsView{page: page{Cards: tc.cards}}
		if e := adminPages.ExecuteTemplate(&out, "settings-more", pg); e != nil {
			t.Fatal(e)
		}
		if got := strings.Contains(out.String(), "<h2>Plugins</h2>"); got != tc.want {
			t.Fatalf("plugins visible %v, want %v", got, tc.want)
		}
	}
}
