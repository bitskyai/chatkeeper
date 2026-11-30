//go:build !noslack && !windows

package web

import (
	"bytes"
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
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
	for _, path := range []string{"/api/emoji?workspace=fixture", "/api/people?workspace=fixture&kind=bot", "/api/folders"} {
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
		"emoji-picker":    picker,
		"people-picker":   people,
		"workflow-editor": workflowEditorView{Mode: editorSetup, Consent: true, Legacy: []string{"An older setting."}, rulesView: &rulesView{}},
		"capabilities":    []pluginapi.Capability{{Key: "builder_steps", State: pluginapi.CapabilityUnavailable, Why: "Needs a paid plan."}},
		"unavailable":     pluginapi.Capability{Key: "builder_steps", State: pluginapi.CapabilityUnavailable},
		"notice":          pluginapi.RateState{},
		"app-update":      pluginapi.AppUpdate{Lines: []string{"a line"}},
		"builder":         nil,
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
	page, e := templates.ReadFile("templates/pages/workflow.html")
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
