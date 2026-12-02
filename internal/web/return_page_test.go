//go:build !noslack && !windows

package web

import (
	"html"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Pages ask browsers not to send Referer (Referrer-Policy: no-referrer), so
// these tests do what a browser does: render the page, take a form as it
// was rendered, and post exactly its fields, with no Referer.

var (
	hiddenInput = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)
	formAction  = regexp.MustCompile(`action="([^"]+)"`)
)

// formsOn is every form on page that posts to a path under /workflow/.
func formsOn(page string) []string {
	var out []string
	for _, form := range strings.Split(page, "<form ")[1:] {
		form, _, _ = strings.Cut(form, "</form>")
		if strings.Contains(form, `action="/workflow/`) {
			out = append(out, form)
		}
	}
	return out
}

// formOn is the first form on page that posts action to path, or "".
func formOn(page, path, action string) string {
	for _, form := range formsOn(page) {
		if strings.Contains(form, `action="`+path+`"`) && strings.Contains(form, `name="action" value="`+action+`"`) {
			return form
		}
	}
	return ""
}

// click posts form as a browser would after its action button was pressed,
// and returns where the answer redirects to.
func click(t *testing.T, send func(method, path string, v url.Values) *httptest.ResponseRecorder, form, action string) string {
	t.Helper()
	if form == "" {
		t.Fatalf("the page has no %s form", action)
	}
	v := url.Values{"action": {action}}
	for _, m := range hiddenInput.FindAllStringSubmatch(form, -1) {
		v.Set(m[1], html.UnescapeString(m[2]))
	}
	res := send("POST", html.UnescapeString(formAction.FindStringSubmatch(form)[1]), v)
	if res.Code != http.StatusSeeOther {
		t.Fatal(action, res.Code, res.Body.String())
	}
	return res.Header().Get("Location")
}

// returnPages are the pages row actions are clicked on, and where each
// click must come back to.
var returnPages = []struct{ name, path, want string }{
	{"home", "/", "/#workspace-fixture"},
	{"workflow", "/workflow?workspace=fixture", "/workflow?workspace=fixture"},
	{"activity", "/activity", "/activity#workspace-fixture"},
	{"activity filtered", "/activity?when=today&show=problems", "/activity?show=problems&when=today#workspace-fixture"},
}

// The pages still ask browsers not to send Referer.
func TestPagesSendNoReferrer(t *testing.T) {
	f := newBuiltinFixture(t, "")
	for _, p := range returnPages {
		if got := f.session()("GET", p.path, nil).Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s: Referrer-Policy %q", p.path, got)
		}
	}
}

// Keep and Delete now on a thread in its undo window return to the page
// they were clicked on: Home, Workflow or Activity.
func TestRowActionReturnsToItsPage(t *testing.T) {
	for _, p := range returnPages[:3] {
		for _, action := range []string{runKeep, runDeleteNow} {
			t.Run(p.name+" "+action, func(t *testing.T) {
				f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, delete: {enabled: true, undo_minutes: 60}}`)
				send := f.session()
				f.react("white_check_mark", "UOWNER", true)
				f.react("wastebasket", "UOWNER", true)
				f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
				page := send("GET", p.path, nil).Body.String()
				if got := click(t, send, formOn(page, "/workflow/run", action), action); got != p.want {
					t.Fatalf("%s on %s returned to %q, want %q", action, p.path, got, p.want)
				}
			})
		}
	}
}

// Working through the Waiting for your OK queue stays on its page: each
// Keep and Delete now, then Keep all, return to the same filter and page.
func TestWaitingQueueActionsReturnToTheirPage(t *testing.T) {
	const path, want = "/activity?show=waiting&page=2", "/activity?page=2&show=waiting#workspace-fixture"
	f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
	seedWaiting(t, f, 150)
	send := f.session()
	for _, action := range []string{runKeep, runDeleteNow, runKeep} {
		page := send("GET", path, nil).Body.String()
		if got := click(t, send, formOn(page, "/workflow/run", action), action); got != want {
			t.Fatalf("%s returned to %q, want %q", action, got, want)
		}
	}
	if n := f.a.waitingCount("fixture"); n != 147 {
		t.Fatal("the three clicks did not act:", n)
	}
	page := send("GET", path, nil).Body.String()
	if got := click(t, send, formOn(page, "/workflow/waiting", waitingKeep), waitingKeep); got != want {
		t.Fatalf("Keep all returned to %q, want %q", got, want)
	}
	if n := f.a.waitingCount("fixture"); n != 0 {
		t.Fatal("still waiting:", n)
	}
}

// Delete all returns to the queue; the brake it trips is answered from
// Home or Activity (Workflow does not show it), and each answer returns to
// its own page.
func TestBrakeAnswerReturnsToItsPage(t *testing.T) {
	for _, p := range returnPages {
		if p.name == "workflow" {
			continue
		}
		for _, decision := range []string{brakeKeep, brakeDelete} {
			t.Run(p.name+" "+decision, func(t *testing.T) {
				f := newBuiltinFixture(t, `{delete: {enabled: true, undo_minutes: 0}}`)
				seedWaiting(t, f, deleteBrakeLimit+1)
				send := f.session()
				queue := send("GET", "/activity?show=waiting", nil).Body.String()
				if got, want := click(t, send, formOn(queue, "/workflow/waiting", waitingDelete), waitingDelete), "/activity?show=waiting#workspace-fixture"; got != want {
					t.Fatalf("Delete all returned to %q, want %q", got, want)
				}
				if tripped, _ := f.a.brake("fixture"); !tripped {
					t.Fatal("the brake did not trip")
				}
				page := send("GET", p.path, nil).Body.String()
				if got := click(t, send, formOn(page, "/workflow/brake", decision), decision); got != p.want {
					t.Fatalf("%s on %s returned to %q, want %q", decision, p.path, got, p.want)
				}
			})
		}
	}
}

// Every form that posts a row action says which page it is on, so none
// depends on Referer: the rendered ones here, and the templates' own
// (Try again and Join appear only after a failure).
func TestEveryActionFormNamesItsPage(t *testing.T) {
	f := newBuiltinFixture(t, `{save_file: {enabled: true, format: md}, delete: {enabled: true, undo_minutes: 60}}`)
	send := f.session()
	f.react("white_check_mark", "UOWNER", true)
	f.react("wastebasket", "UOWNER", true)
	f.waitRun("scheduled", stepIs(stepDelete, statusScheduled))
	for path, from := range map[string]string{"/": "/", "/workflow?workspace=fixture": "/workflow", "/activity?when=week&q=x": "/activity?q=x&amp;when=week"} {
		forms := formsOn(send("GET", path, nil).Body.String())
		if len(forms) == 0 {
			t.Fatal(path, "shows no action form")
		}
		for _, form := range forms {
			if !strings.Contains(form, `<input type="hidden" name="from" value="`+from+`">`) {
				t.Errorf("%s: a form does not say it is on %q: %s", path, from, form)
			}
		}
	}
	posts := 0
	for _, glob := range templateGlobs {
		names, e := fs.Glob(templates, glob)
		if e != nil {
			t.Fatal(e)
		}
		for _, name := range names {
			raw, e := templates.ReadFile(name)
			if e != nil {
				t.Fatal(e)
			}
			for _, form := range strings.Split(string(raw), "<form ")[1:] {
				form, _, _ = strings.Cut(form, "</form>")
				if !strings.Contains(form, `action="/workflow/`) && !strings.Contains(form, `action="{{.Post}}"`) {
					continue
				}
				posts++
				if !strings.Contains(form, `name="from"`) {
					t.Errorf("%s: a form posting a row action lacks the from field: %.160s", name, form)
				}
			}
		}
	}
	if posts < 5 {
		t.Fatal("found only", posts, "action forms in the templates")
	}
}

// Whatever a form claims, the answer goes to Home, Workflow or Activity on
// this server, and Activity keeps only its own filters.
func TestBackIsAlwaysAKnownLocalPage(t *testing.T) {
	for from, want := range map[string]string{
		"/":                                      "/#workspace-fixture",
		"/workflow":                              "/workflow?workspace=fixture",
		"/activity":                              "/activity#workspace-fixture",
		"/activity?page=2&show=waiting":          "/activity?page=2&show=waiting#workspace-fixture",
		"/activity?show=waiting&page=3&q=x":      "/activity?page=3&show=waiting#workspace-fixture",
		"/activity?download=1&lines=1&next=//e":  "/activity#workspace-fixture",
		"https://evil.example/activity?when=x":   "/activity#workspace-fixture",
		"//evil.example/workflow":                "/workflow?workspace=fixture",
		"//evil.example":                         "/#workspace-fixture",
		"https://evil.example/":                  "/#workspace-fixture",
		`/\evil.example`:                         "/#workspace-fixture",
		"/settings/":                             "/#workspace-fixture",
		"/activity/../settings":                  "/#workspace-fixture",
		"/activity\r\nLocation: //evil.example/": "/#workspace-fixture",
		"javascript:alert(1)":                    "/#workspace-fixture",
		"%zz":                                    "/#workspace-fixture",
		"":                                       "/#workspace-fixture",
	} {
		r := httptest.NewRequest("POST", "http://127.0.0.1/workflow/run", strings.NewReader(url.Values{"from": {from}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		// The form wins over a Referer, which browsers do not send here.
		r.Header.Set("Referer", "http://127.0.0.1/settings/")
		if got := back(r, "fixture"); got != want {
			t.Errorf("from %q: back to %q, want %q", from, got, want)
		}
	}
}
