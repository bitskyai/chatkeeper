//go:build !noslack && !windows

package web

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// newStepsDeleteOffFixture is a workspace whose steps run from the
// platform's automation tool, with deleting off.
func newStepsDeleteOffFixture(t *testing.T) *workflowFixture {
	f := newWorkflowFixture(t, true)
	f.fake.Overrides["auth.test"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "chat:write,users:read,channels:history,groups:history")
		fmt.Fprint(w, `{"ok":true,"team_id":"TFIXTURE","user_id":"UBOT","bot_id":"BFIXTURE"}`)
	}
	path := filepath.Join(f.home, "config.yaml")
	b, _ := os.ReadFile(path)
	if e := os.WriteFile(path, []byte(strings.Replace(string(b), "cleanup: {enabled: true", "cleanup: {enabled: false", 1)), 0600); e != nil {
		t.Fatal(e)
	}
	if e := f.a.Manager.Reload(); e != nil {
		t.Fatal(e)
	}
	f.waitConnected()
	return f
}

// A workspace whose steps run from the platform's automation tool turns its
// delete step on and off with Rules' Delete switch: with the consent, with
// a new start for the delete epoch, and without leaving its steps for the
// rule. Integrations says which it is and links there.
func TestRulesDeleteTogglesBuilderDeleteStep(t *testing.T) {
	f := newStepsDeleteOffFixture(t)
	workspace := func() pluginapi.Workspace {
		entry, ok := f.a.Manager.Entry("fixture")
		if !ok {
			t.Fatal("workspace not running")
		}
		return entry.Workspace
	}
	if ws := workspace(); ws.Cleanup.Enabled || !builderSteps(ws) {
		t.Fatal("fixture is not a step workspace with delete off", ws.Cleanup, ws.Workflow.Mode)
	}
	link := "https://fixture.slack.com/archives/CFIXTURE/p1000000000000001"
	if c := f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": link}); c.Method != "functions.completeSuccess" {
		t.Fatal("archive failed", c.Body)
	}
	// Off: the step says where to turn it on.
	wantError(t, f.run(pluginapi.ActionDeleteThread, map[string]any{"message_link": link, "user_id": "UOWNER"}), "turn Delete on in ChatKeeper Rules")

	login := httptest.NewRecorder()
	f.a.ServeHTTP(login, httptest.NewRequest("GET", "http://127.0.0.1/login?token=synthetic-launch", nil))
	cookie := login.Result().Cookies()[0]
	send := func(method, path string, v url.Values) string {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, r)
		return w.Body.String()
	}
	integrations := send("GET", "/settings/integrations?workspace=fixture", nil)
	if !strings.Contains(integrations, `The delete step is off, so it deletes nothing. <a href="/workflow?workspace=fixture">Turn Delete on in Workflow</a>`) {
		t.Fatal("Integrations does not lead to Rules", visible(integrations))
	}
	rules := send("GET", "/workflow?workspace=fixture", nil)
	csrf := csrfOf(t, rules)
	if !strings.Contains(rules, `role="switch" aria-checked="false"`) || !strings.Contains(html.UnescapeString(rules), "The delete step in your Slack workflows will delete a saved thread from Slack each time it runs and you confirm it there.") {
		t.Fatal("Rules lacks the switch or the consent for steps", visible(rules))
	}
	// An epoch left from an earlier rule must not survive the new start.
	if _, e := f.a.db.Exec("INSERT INTO delete_epochs(workspace,signature,since,all_armed,id,view) VALUES('fixture','earlier',1,1,'earlier','')"); e != nil {
		t.Fatal(e)
	}
	if _, e := f.a.db.Exec("INSERT INTO delete_armed(workspace,channel,armed_at) VALUES('fixture','CFIXTURE',1)"); e != nil {
		t.Fatal(e)
	}

	// No consent, no delete.
	page := send("POST", "/workflow?workspace=fixture", url.Values{"csrf": {csrf}, "delete": {"on"}})
	if !strings.Contains(page, "Confirm that marked threads will be deleted") || workspace().Cleanup.Enabled {
		t.Fatal("delete turned on without the consent", visible(page))
	}
	page = send("POST", "/workflow?workspace=fixture", url.Values{"csrf": {csrf}, "delete": {"on"}, "consent": {"1"}})
	if !strings.Contains(page, "Delete is on. The delete step in your Slack workflows now deletes a thread after you confirm it there.") || !strings.Contains(page, `role="switch" aria-checked="true"`) {
		t.Fatal("delete not turned on", visible(page))
	}
	ws := workspace()
	if !ws.Cleanup.Enabled || !builderSteps(ws) || ws.Workflow.Delete.Enabled {
		t.Fatal("Delete on left the steps for the rule, or did not enable them", ws.Cleanup, ws.Workflow)
	}
	if owners := ws.CleanupApproval().Owners; len(owners) != 1 || owners[0] != "UOWNER" {
		t.Fatal("who may delete changed", owners)
	}
	var epochs, armed int
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_epochs WHERE workspace='fixture'").Scan(&epochs)
	_ = f.a.db.QueryRow("SELECT count(*) FROM delete_armed WHERE workspace='fixture'").Scan(&armed)
	if epochs != 0 || armed != 0 {
		t.Fatal("an earlier delete epoch stayed armed", epochs, armed)
	}
	if integrations = send("GET", "/settings/integrations?workspace=fixture", nil); !strings.Contains(integrations, `The delete step is on`) || !strings.Contains(integrations, `<a href="/workflow?workspace=fixture">Turn Delete off in Workflow</a>`) {
		t.Fatal("Integrations does not show the step on", visible(integrations))
	}

	// On: the step deletes, still only after its person confirms.
	f.waitConnected()
	if f.fake.Calls("chat.delete") != 0 {
		t.Fatal("turning Delete on deleted something")
	}
	c := f.runAs("UOWNER", pluginapi.ActionDeleteThread, map[string]any{"message_link": link})
	if c.Method != "functions.completeSuccess" || f.fake.Calls("chat.delete") != 1 {
		t.Fatal("delete step did not delete after Delete on", c.Method, c.Body)
	}

	// Off again from the same switch; the steps stay.
	page = send("POST", "/workflow?workspace=fixture", url.Values{"csrf": {csrf}, "delete": {"off"}})
	if ws = workspace(); ws.Cleanup.Enabled || !builderSteps(ws) || !strings.Contains(page, `role="switch" aria-checked="false"`) {
		t.Fatal("Delete off did not stop the delete step", ws.Cleanup, visible(page))
	}
}
