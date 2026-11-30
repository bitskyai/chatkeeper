//go:build !noslack && !windows

package web

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi/pluginapitest"
)

const scaffoldNav = `<a href="/">Home</a><a href="/workflow">Workflow</a><a href="/threads">Saved threads</a><a href="/activity">Activity</a><a href="/settings/">Settings</a>`

// Every page carries the same five links, and each one opens.
func TestNavOpensTheRenamedPages(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	for _, path := range []string{"/", "/workflow?workspace=fixture", "/workflow", "/threads", "/threads?q=fixture", "/activity", "/settings/", "/view/"} {
		w := send("GET", path, nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), scaffoldNav) {
			t.Errorf("%s: %d, nav present: %v", path, w.Code, strings.Contains(w.Body.String(), scaffoldNav))
		}
	}
	for _, name := range []string{"workflow", "threads", "activity", "settings", "setup", "picker"} {
		link := `<link rel="stylesheet" href="/static/css/` + name + `.css">`
		if !strings.Contains(send("GET", "/", nil).Body.String(), link) {
			t.Errorf("layout does not link %s.css", name)
		}
		if w := send("GET", "/static/css/"+name+".css", nil); w.Code != 200 {
			t.Errorf("%s.css: %d", name, w.Code)
		}
	}
	if w := send("GET", "/threads/anything", nil); w.Code != 404 {
		t.Errorf("/threads/anything: %d", w.Code)
	}
	// Settings > Integrations also answers under its coming name.
	old, renamed := send("GET", "/settings/integrations?workspace=fixture", nil), send("GET", "/settings/builder?workspace=fixture", nil)
	if old.Code != 200 || renamed.Code != 200 || old.Body.String() != renamed.Body.String() {
		t.Errorf("integrations %d, builder %d", old.Code, renamed.Code)
	}
}

// A bookmark or an open tab of a renamed page lands on the new one, with
// its query, whatever the method.
func TestOldAddressesRedirect(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	for _, c := range []struct{ method, from, to string }{
		{"GET", "/rules", "/workflow"},
		{"GET", "/rules/", "/workflow"},
		{"GET", "/rules?workspace=fixture&open=channels", "/workflow?workspace=fixture&open=channels"},
		{"POST", "/rules?workspace=fixture", "/workflow?workspace=fixture"},
		{"POST", "/rules/run", "/workflow/run"},
		{"POST", "/rules/brake", "/workflow/brake"},
		{"GET", "/logs", "/activity"},
		{"GET", "/logs/", "/activity"},
		{"GET", "/logs/?download=1&filter=archive", "/activity?download=1&filter=archive"},
		{"GET", "/search", "/threads"},
		{"GET", "/search?q=fixture", "/threads?q=fixture"},
		{"GET", "/view", "/threads"},
	} {
		w := send(c.method, c.from, url.Values{})
		if w.Code != 308 || w.Header().Get("Location") != c.to {
			t.Errorf("%s %s: %d to %q, want 308 to %q", c.method, c.from, w.Code, w.Header().Get("Location"), c.to)
		}
	}
	for _, path := range []string{"/rulesets", "/logsx", "/searching", "/viewer"} {
		if movedTo(path) != "" {
			t.Errorf("%s is not a renamed page", path)
		}
	}
}

// The endpoints pages call need the administrator's session and, to change
// anything, the CSRF token. Those not built yet say so.
func TestPageEndpointsAreRoutedBehindTheSession(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	csrf := csrfOf(t, send("GET", "/workflow?workspace=fixture", nil).Body.String())
	for path := range pageAPI {
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1"+path, nil))
		if w.Code != 401 {
			t.Errorf("%s without a session: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/api/emoji?workspace=fixture", "/api/people?workspace=fixture&kind=bot"} {
		if w := send("GET", path, nil); w.Code != 501 || !strings.Contains(w.Body.String(), "not available yet") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if w := send("POST", "/api/app-update/check", url.Values{"workspace": {"fixture"}}); w.Code != 403 {
		t.Errorf("a POST without the CSRF token: %d", w.Code)
	}
	if w := send("POST", "/api/app-update/check", url.Values{"workspace": {"fixture"}, "csrf": {csrf}}); w.Code != 501 {
		t.Errorf("app-update check: %d", w.Code)
	}
	// The archive API is untouched.
	if w := send("GET", "/api/openapi.json", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"/api/facts/refresh"`) {
		t.Errorf("openapi: %d", w.Code)
	}
}

// Snapshot contract: directory() answers from the plugin's FactReader and
// keeps the answer; "Refresh list" asks the plugin and drops what was kept.
func TestDirectoryReadsFactsAndRefreshDropsThem(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	csrf := csrfOf(t, send("GET", "/workflow?workspace=fixture", nil).Body.String())
	if _, ok := f.a.running("fixture").Entry.Plugin.(pluginapi.FactReader); !ok {
		t.Fatal("the fixture's plugin has no FactReader")
	}
	// The Workflow page has read the directory already; start from nothing kept.
	f.a.forgetFacts("fixture")
	before := f.fake.Calls("users.list")
	facts := f.a.directory(context.Background(), "fixture")
	if len(facts.People) == 0 || len(facts.Channels) == 0 || len(facts.Emoji) == 0 || facts.Plan.State != pluginapi.PlanUnknown {
		t.Fatalf("people %d channels %d emoji %d plan %+v", len(facts.People), len(facts.Channels), len(facts.Emoji), facts.Plan)
	}
	for _, p := range facts.People {
		if p.Kind != pluginapi.KindPerson || p.ID == "" || p.Label == "" {
			t.Fatalf("%+v", p)
		}
	}
	read := f.fake.Calls("users.list") - before
	if read == 0 {
		t.Fatal("the first read did not reach the plugin")
	}
	f.a.directory(context.Background(), "fixture")
	if n := f.fake.Calls("users.list") - before; n != read {
		t.Fatalf("a second read within the minute read members again (%d, then %d)", read, n)
	}
	if got := f.a.directory(context.Background(), "nobody"); len(got.People)+len(got.Channels)+len(got.Emoji) != 0 {
		t.Fatal("an unknown workspace has facts")
	}

	for _, c := range []struct {
		method string
		form   url.Values
		want   int
	}{
		{"GET", url.Values{"workspace": {"fixture"}, "kind": {"people"}}, 405},
		{"POST", url.Values{"workspace": {"fixture"}, "kind": {"people"}}, 403},
		{"POST", url.Values{"workspace": {"fixture"}, "kind": {"weather"}, "csrf": {csrf}}, 400},
		{"POST", url.Values{"workspace": {"nobody"}, "kind": {"people"}, "csrf": {csrf}}, 400},
		{"POST", url.Values{"workspace": {"fixture"}, "kind": {"people"}, "csrf": {csrf}}, 200},
	} {
		path := "/api/facts/refresh"
		if c.method == "GET" {
			path += "?" + c.form.Encode()
		}
		if w := send(c.method, path, c.form); w.Code != c.want {
			t.Errorf("%s %v: %d, want %d: %s", c.method, c.form, w.Code, c.want, w.Body.String())
		}
	}
	f.a.directory(context.Background(), "fixture")
	if n := f.fake.Calls("users.list") - before; n <= read {
		t.Fatal("after a refresh the kept answer was still used")
	}

	// The store handed to plugins keeps what it is given.
	store := newFactStore(nil)
	if e := store.Put(pluginapi.FactRecord{Workspace: "fixture", Kind: pluginapi.FactPlan, Version: 1}); e != nil {
		t.Fatal(e)
	}
	if r, ok := store.Get("fixture", pluginapi.FactPlan); !ok || r.Version != 1 || f.a.facts == nil || f.a.factEnv(f.a.running("fixture").Entry).Facts == nil {
		t.Fatal("fact store")
	}
}

// Picker, editor and setup contracts: every partial another pull request
// includes exists under its frozen name and takes its frozen argument.
func TestSharedPartialsExistAndTakeTheirArguments(t *testing.T) {
	picker, e := dict("Name", "trigger", "Value", "file_cabinet", "Exclude", []string{"inbox_tray"}, "Workspace", "fixture")
	if e != nil || picker["Name"] != "trigger" || len(picker) != 4 {
		t.Fatal(e, picker)
	}
	if _, e := dict("Name"); e == nil {
		t.Fatal("dict took a name without a value")
	}
	if _, e := dict(1, "x"); e == nil {
		t.Fatal("dict took a name that is not a string")
	}
	people, _ := dict("Name", "owners", "Values", []string{"UOWNER"}, "Workspace", "fixture")
	for name, arg := range map[string]any{
		"emoji-picker":  picker,
		"people-picker": people,
		"capabilities":  []pluginapi.Capability{{Key: "builder_steps", State: pluginapi.CapabilityUnavailable, Why: "Needs a paid plan."}},
		"unavailable":   pluginapi.Capability{Key: "builder_steps", State: pluginapi.CapabilityUnavailable},
		"notice":        pluginapi.RateState{},
		"app-update":    pluginapi.AppUpdate{Lines: []string{"a line"}},
		"builder":       nil,
	} {
		var out bytes.Buffer
		if pages.Lookup(name) == nil {
			t.Errorf("no partial named %q", name)
			continue
		}
		if e := pages.ExecuteTemplate(&out, name, arg); e != nil || out.Len() != 0 {
			t.Errorf("%s: %v, %q (empty until its owner builds it)", name, e, out.String())
		}
	}
	// The workflow editor is built: it renders in both modes, also from a
	// view that holds nothing yet.
	for _, mode := range []string{editorPage, editorSetup} {
		var out bytes.Buffer
		view := &rulesView{Mode: mode, Legacy: []string{"An older setting."}}
		if e := pages.ExecuteTemplate(&out, "workflow-editor", view.Editor()); e != nil || !strings.Contains(out.String(), "Starts when") {
			t.Errorf("workflow-editor in mode %s: %v, %q", mode, e, out.String())
		}
	}
	// One file, one owner: every page and partial the plan names is there.
	for _, file := range []string{"layout.html",
		"pages/home.html", "pages/setup_connect.html", "pages/setup_workflow.html", "pages/setup_try.html", "pages/workflow.html", "pages/threads.html", "pages/activity.html", "pages/settings.html", "pages/auth.html",
		"partials/workflow_editor.html", "partials/emoji_picker.html", "partials/people_picker.html", "partials/capabilities.html", "partials/unavailable.html", "partials/notice.html", "partials/recent.html", "partials/app_update.html", "partials/builder.html"} {
		if _, e := templates.ReadFile("templates/" + file); e != nil {
			t.Errorf("missing template %s", file)
		}
	}
	if dev, e := func() (any, error) {
		t.Chdir("../..")
		return devPages()
	}(); e != nil || dev == nil {
		t.Errorf("the templates do not parse from the working tree: %v", e)
	}
}

// Workflow-editor contract: the form's field names are today's, the ones
// the single write path reads.
func TestWorkflowFieldNamesAreTheOnesTheWritePathReads(t *testing.T) {
	src, e := os.ReadFile("workflow_apply.go")
	if e != nil {
		t.Fatal(e)
	}
	for _, field := range workflowFields {
		if !bytes.Contains(src, []byte(`"`+field+`"`)) {
			t.Errorf("applyRule does not read %q", field)
		}
	}
	page, e := templates.ReadFile("templates/partials/workflow_editor.html")
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range []struct{ field, value string }{{fieldWho, whoOwner}, {fieldWho, whoPeople}, {fieldWho, whoAny}, {fieldChannelMode, channelsAuto}, {fieldChannelMode, channelsPick}} {
		if !bytes.Contains(page, []byte(`name="`+c.field+`" value="`+c.value+`"`)) {
			t.Errorf("the page has no %s=%s", c.field, c.value)
		}
	}
	if editorPage == editorSetup {
		t.Fatal("editor modes")
	}
}

// cookieSession signs in and returns a sender that, unlike session(), also
// hands back the request it sent.
func cookieSession(t *testing.T, a *App) func(method, path string, v url.Values) (*httptest.ResponseRecorder, *http.Request) {
	t.Helper()
	login := httptest.NewRecorder()
	a.ServeHTTP(login, httptest.NewRequest("GET", "http://127.0.0.1/login?token=synthetic-launch", nil))
	cookie := login.Result().Cookies()[0]
	return func(method, path string, v url.Values) (*httptest.ResponseRecorder, *http.Request) {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w, r
	}
}

// startSetup opens a setup in a new session and returns it.
func startSetup(t *testing.T, f *builtinFixture) (send func(method, path string, v url.Values) (*httptest.ResponseRecorder, *http.Request), csrf string, z *wizard) {
	t.Helper()
	send = cookieSession(t, f.a)
	page, _ := send("GET", "/workflow?workspace=fixture", nil)
	csrf = csrfOf(t, page.Body.String())
	if w, _ := send("POST", "/setup/start", url.Values{"csrf": {csrf}, "platform": {f.a.running("fixture").Entry.Plugin.Manifest().ID}}); w.Code != 303 {
		t.Fatal("setup did not start", w.Code, w.Body.String())
	}
	f.a.mu.Lock()
	defer f.a.mu.Unlock()
	if len(f.a.wizards) != 1 {
		t.Fatal("setups", len(f.a.wizards))
	}
	for _, z = range f.a.wizards {
	}
	return send, csrf, z
}

// Setup contract: while a workspace is being connected, the pasted-token
// endpoint is routed to its owner's handler, behind the session and the
// CSRF token, and says it is not built yet.
func TestSetupPasteIsRoutedDuringConnect(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	outside := f.session()
	outsideCSRF := csrfOf(t, outside("GET", "/workflow?workspace=fixture", nil).Body.String())
	if w := outside("POST", "/setup/paste", url.Values{"csrf": {outsideCSRF}, "token": {"xoxb-synthetic"}}); w.Code != 303 || w.Header().Get("Location") != "/setup/" {
		t.Errorf("with no setup open: %d to %q", w.Code, w.Header().Get("Location"))
	}
	send, csrf, z := startSetup(t, f)
	if z.Step != 0 {
		t.Fatal("not on Connect", z.Step)
	}
	for _, c := range []struct {
		method string
		form   url.Values
		want   int
	}{
		{"POST", url.Values{"token": {"xoxb-synthetic"}}, 403},
		{"GET", nil, 405},
		{"POST", url.Values{"csrf": {csrf}, "token": {"xoxb-synthetic"}}, 501},
	} {
		w, _ := send(c.method, "/setup/paste", c.form)
		if w.Code != c.want {
			t.Errorf("%s %v: %d, want %d: %s", c.method, c.form, w.Code, c.want, w.Body.String())
		}
	}
	if w, _ := send("POST", "/setup/paste", url.Values{"csrf": {csrf}}); !strings.Contains(w.Body.String(), "not available yet") {
		t.Errorf("the stub answered %q", w.Body.String())
	}
	if w, _ := send("GET", "/setup/nowhere", nil); w.Code != 404 {
		t.Errorf("an unknown setup address: %d", w.Code)
	}
	w := httptest.NewRecorder()
	f.a.ServeHTTP(w, httptest.NewRequest("POST", "http://127.0.0.1/setup/paste", nil))
	if w.Code != 401 {
		t.Errorf("without a session: %d", w.Code)
	}
}

// Snapshot contract, before saving: the setup screens read the facts of
// the workspace being connected from the tokens pasted so far, through the
// same plugin FactReader, under the name setupWorkspace. Nothing is read
// before a token is pasted, another visitor's session sees nothing, and
// what was kept goes when the setup ends.
func TestSetupReadsFactsBeforeTheWorkspaceIsSaved(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send, csrf, z := startSetup(t, f)
	_, r := send("GET", "/setup/step", nil)
	refresh := func(kind string) int {
		w, _ := send("POST", "/api/facts/refresh", url.Values{"csrf": {csrf}, "workspace": {setupWorkspace}, "kind": {kind}})
		return w.Code
	}
	z.mu.Lock()
	z.Credentials = pluginapi.Credentials{}
	z.mu.Unlock()
	before := f.fake.Calls("users.list")
	if got := f.a.requestDirectory(r, setupWorkspace); len(got.People)+len(got.Emoji) != 0 || f.fake.Calls("users.list") != before {
		t.Fatal("facts were read before a token was pasted")
	}
	if code := refresh("people"); code != 400 {
		t.Fatalf("refresh before a token: %d", code)
	}

	z.mu.Lock()
	z.Credentials = maps.Clone(f.a.running("fixture").Entry.Credentials)
	z.CredentialVersion++
	facts := f.a.setupDirectory(context.Background(), z)
	id := z.factsWorkspace()
	z.mu.Unlock()
	saved := f.a.directory(context.Background(), "fixture")
	if len(facts.People) == 0 || len(facts.Emoji) == 0 || len(facts.People) != len(saved.People) || len(facts.Emoji) != len(saved.Emoji) || len(facts.Channels) != len(saved.Channels) {
		t.Fatalf("setup: people %d channels %d emoji %d; saved: %d %d %d", len(facts.People), len(facts.Channels), len(facts.Emoji), len(saved.People), len(saved.Channels), len(saved.Emoji))
	}
	if !strings.HasPrefix(id, setupWorkspace+":") || f.a.running(id) != nil || f.a.running(setupWorkspace) != nil {
		t.Fatalf("setup facts are kept under %q", id)
	}
	read := f.fake.Calls("users.list")
	if got := f.a.requestDirectory(r, setupWorkspace); len(got.People) != len(facts.People) || f.fake.Calls("users.list") != read {
		t.Fatal("the page's read did not use what the setup had read")
	}
	if got := f.a.requestDirectory(r, "fixture"); len(got.People) != len(saved.People) {
		t.Fatal("a saved workspace is still read by its id")
	}
	if code := refresh("weather"); code != 400 {
		t.Fatalf("refresh of an unknown kind: %d", code)
	}
	if code := refresh("people"); code != 200 {
		t.Fatalf("refresh during setup: %d", code)
	}
	if f.a.requestDirectory(r, setupWorkspace); f.fake.Calls("users.list") == read {
		t.Fatal("after a refresh the kept answer was still used")
	}

	// Someone else's session has no setup, so no facts.
	other := cookieSession(t, f.a)
	page, otherRequest := other("GET", "/workflow?workspace=fixture", nil)
	if got := f.a.requestDirectory(otherRequest, setupWorkspace); len(got.People)+len(got.Emoji) != 0 {
		t.Fatal("another session read this setup's facts")
	}
	if w, _ := other("POST", "/api/facts/refresh", url.Values{"csrf": {csrfOf(t, page.Body.String())}, "workspace": {setupWorkspace}, "kind": {"people"}}); w.Code != 400 {
		t.Fatalf("another session refreshed this setup: %d", w.Code)
	}

	// Ending the setup drops what was kept for it.
	if e := f.a.facts.Put(pluginapi.FactRecord{Workspace: id, Kind: pluginapi.FactPlan, Version: 1}); e != nil {
		t.Fatal(e)
	}
	if w, _ := send("POST", "/setup/finish", url.Values{"csrf": {csrf}}); w.Code != 303 {
		t.Fatal("finish", w.Code)
	}
	if _, kept := f.a.facts.Get(id, pluginapi.FactPlan); kept {
		t.Fatal("a finished setup left its facts behind")
	}
	if _, kept := factsCache.Load(factsKey{f.a, id}); kept {
		t.Fatal("a finished setup left its answer behind")
	}
	if got := f.a.requestDirectory(r, setupWorkspace); len(got.People) != 0 {
		t.Fatal("a finished setup still has facts")
	}
}

// The same seam against the fake reader: one read per pasted token, a new
// read when a token is pasted again, and none for a plugin without facts.
func TestSetupFactsAgainstTheFakeReader(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	fixture := pluginapitest.Fixture(pluginapi.PlanFree)
	fake := pluginapitest.NewFakeFacts(fixture)
	src := factSource{ws: pluginapi.Workspace{ID: setupWorkspace + ":fake"}, reader: fake, version: 1}
	for range 2 {
		if got := f.a.factsFrom(context.Background(), src); len(got.People) != len(fixture.People) || got.Plan.State != pluginapi.PlanFree {
			t.Fatalf("people %d plan %+v", len(got.People), got.Plan)
		}
	}
	if n := fake.Count("Facts"); n != 1 {
		t.Fatalf("read %d times for one token", n)
	}
	src.version = 2
	f.a.factsFrom(context.Background(), src)
	if calls := fake.Calls(); len(calls) != 2 || calls[1].Workspace != src.ws.ID {
		t.Fatalf("a pasted token did not read again: %+v", calls)
	}
	f.a.forgetFacts(src.ws.ID)
	f.a.factsFrom(context.Background(), src)
	if n := fake.Count("Facts"); n != 3 {
		t.Fatalf("forgetting did not drop the answer (%d reads)", n)
	}
	if got := f.a.factsFrom(context.Background(), factSource{ws: src.ws}); len(got.People) != 0 {
		t.Fatal("a plugin without a FactReader has facts")
	}
	f.a.forgetSetupFacts(nil)
}

// Sign out is shown when showSignOut says so and for no other reason: the
// layout does not decide from the CSRF token.
func TestSignOutIsShownByItsOwnSwitch(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	layout, e := templates.ReadFile("templates/layout.html")
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(layout, []byte(`{{if .SignOut}}<form method="post" action="/logout">`)) || bytes.Contains(layout, []byte(`{{if .CSRF}}`)) {
		t.Fatal("the layout decides Sign out by something other than .SignOut")
	}
	const form = `<form method="post" action="/logout">`
	for _, c := range []struct {
		p    page
		want bool
	}{{page{Title: "Fixture", CSRF: "synthetic-csrf"}, false}, {page{Title: "Fixture"}, false}} {
		if got := f.a.showSignOut(c.p); got != c.want {
			t.Errorf("showSignOut(%+v) = %v", c.p.CSRF, got)
		}
		w := httptest.NewRecorder()
		f.a.render(w, c.p)
		if got := strings.Contains(w.Body.String(), form); got != c.want {
			t.Errorf("csrf %q: Sign out shown %v", c.p.CSRF, got)
		}
		// The switch alone decides, whatever the page carries.
		for _, shown := range []bool{true, false} {
			var out bytes.Buffer
			p := c.p
			p.SignOut = shown
			if e := pages.ExecuteTemplate(&out, "admin", p); e != nil || strings.Contains(out.String(), form) != shown {
				t.Errorf("csrf %q, SignOut %v: %v, shown %v", p.CSRF, shown, e, strings.Contains(out.String(), form))
			}
		}
	}
	send := f.session()
	if page := send("GET", "/", nil).Body.String(); strings.Contains(page, form) || strings.Contains(page, ">Sign out<") {
		t.Fatal("desktop page offers Sign out")
	}
	w := httptest.NewRecorder()
	f.a.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/", nil))
	if strings.Contains(w.Body.String(), form) {
		t.Fatal("the sign-in page offers Sign out")
	}
}

// The folder dialog is asked for by a page: the session and the CSRF token
// open it, as the design says. The launcher's token still reaches it, and
// outside the desktop app it does not exist.
func TestFolderDialogTakesTheSessionAndCSRF(t *testing.T) {
	original := nativeFolderDialog
	nativeFolderDialog = nil
	t.Cleanup(func() { nativeFolderDialog = original })
	f, _, _ := newRulesFixture(t)
	const path = "/api/desktop/pick-folder"
	send := f.session()
	csrf := csrfOf(t, send("GET", "/workflow?workspace=fixture", nil).Body.String())
	if w := desktopRequest(f.a, "POST", path, "", ""); w.Code != 401 {
		t.Errorf("no session and no token: %d", w.Code)
	}
	if w := desktopRequest(f.a, "POST", path, "wrong-token", ""); w.Code != 401 {
		t.Errorf("a wrong token: %d", w.Code)
	}
	if w := send("POST", path, nil); w.Code != 403 {
		t.Errorf("a session without the CSRF token: %d", w.Code)
	}
	if w := send("POST", path, url.Values{"csrf": {"wrong"}}); w.Code != 403 {
		t.Errorf("a session with a wrong CSRF token: %d", w.Code)
	}
	if w := send("POST", path, url.Values{"csrf": {csrf}}); w.Code != 501 || !strings.Contains(w.Body.String(), "not available yet") {
		t.Errorf("a session with the CSRF token: %d %s", w.Code, w.Body.String())
	}
	if w := send("GET", path, nil); w.Code != 405 {
		t.Errorf("GET: %d", w.Code)
	}
	if w := desktopRequest(f.a, "POST", path, "synthetic-launch", ""); w.Code != 501 {
		t.Errorf("the launcher's token: %d", w.Code)
	}
	// The rest of the launcher's API still takes only its token.
	if w := send("GET", "/api/desktop/status", nil); w.Code != 401 {
		t.Errorf("status with a session: %d", w.Code)
	}

	server, e := NewApp(Options{Home: t.TempDir(), Host: "127.0.0.1", Mode: "server", SetupCode: "synthetic-setup-code", LaunchToken: "synthetic-launch"})
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	w := httptest.NewRecorder()
	server.pickFolder(w, httptest.NewRequest("POST", "http://127.0.0.1"+path, nil))
	if w.Code != 404 {
		t.Errorf("server mode: %d", w.Code)
	}
	if w := desktopRequest(server, "POST", path, "synthetic-launch", ""); w.Code == 501 || w.Code == 200 {
		t.Errorf("server mode with a token: %d", w.Code)
	}
}
