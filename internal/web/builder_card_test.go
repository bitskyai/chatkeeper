//go:build !noslack && !windows

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi/pluginapitest"
	"github.com/chromedp/chromedp"
)

// stepsPlugin is a platform whose card state the test sets.
type stepsPlugin struct {
	pluginapi.Plugin
	card  pluginapi.Capability
	note  string
	added int
}

func (*stepsPlugin) Manifest() pluginapi.Manifest { return pluginapi.Manifest{Name: "Fixture"} }
func (*stepsPlugin) CredentialSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (*stepsPlugin) ActionSetup(actions []pluginapi.ActionSpec) pluginapi.ActionGuide {
	return pluginapi.ActionGuide{Steps: actions}
}
func (p *stepsPlugin) StepsCard(context.Context, pluginapi.Workspace, pluginapi.Env) (pluginapi.Capability, pluginapi.AppUpdate, string) {
	return p.card, pluginapi.AppUpdate{Lines: []string{"# At the end, add:", "functions:"}, EditURL: "https://example.com/edit", InstallURL: "https://example.com/install"}, p.note
}
func (p *stepsPlugin) StepsAdded(context.Context, pluginapi.Workspace, pluginapi.Env) error {
	p.added++
	return nil
}

// cardLines extracts visible blocks; wrappedCardLines measures their text.
func cardLines(t *testing.T, c *builderCard) []string {
	t.Helper()
	var b strings.Builder
	if e := pages.ExecuteTemplate(&b, "builder", c); e != nil {
		t.Fatal(e)
	}
	markup := regexp.MustCompile(`</(h3|p|form|section)>`).ReplaceAllString(b.String(), "\n")
	var lines []string
	for _, l := range strings.Split(html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(markup, " ")), "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// The card is at most eight lines in every state, always says why, and
// shows a control only where it works (design 2.6, the three rules).
func TestBrowserBuilderCardEveryState(t *testing.T) {
	if os.Getenv("CHATKEEPER_E2E") != "1" {
		t.Skip("set CHATKEEPER_E2E=1 for rendered line measurements")
	}
	alloc, stop := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.NoSandbox, chromedp.WindowSize(1280, 900))...)
	defer stop()
	browser, cancel := chromedp.NewContext(alloc)
	defer cancel()
	browser, timeout := context.WithTimeout(browser, 30*time.Second)
	defer timeout()
	a := &App{opts: Options{Config: filepath.Join(t.TempDir(), "config.yaml")}}
	if e := os.WriteFile(a.opts.Config, []byte("workspaces: []\n"), 0600); e != nil {
		t.Fatal(e)
	}
	const long = "Last run failed: the step has no message link. In the platform, edit the step → Message link → {} Insert a variable → Link to the message that was reacted to."
	for _, c := range []struct {
		state, label, fix, note string
		on, wantSwitch, wantHow bool
	}{
		{builderNotAvailable, "Not available", "Open Workflow", "", false, false, false},
		{builderPlanUnknown, "Not known yet", "Update the app", "", false, false, false},
		{"needs_token", "Needs the App-Level Token", "Add it", "", false, false, false},
		{"not_connected", "Not connected", "Check the token", "", false, false, false},
		{builderAdd, "Add the steps", "Update the app", "", false, false, false},
		// Steps that are on can be turned off, whatever is missing.
		{builderAdd, "Add the steps", "Update the app", "", true, true, false},
		{builderAlmost, "Almost ready", "Open Workflow Builder", "Nothing arrived yet. Check that the workflow is published.", true, true, true},
		{builderReady, "● Ready", "Open Workflow Builder", long, true, true, true},
		{builderAlmost, "Off", "Open Workflow Builder", "", false, true, false},
		{builderReady, "Off", "Open Workflow Builder", long, false, true, false},
	} {
		t.Run(fmt.Sprintf("%s on=%v", c.state, c.on), func(t *testing.T) {
			why := map[string]string{
				builderNotAvailable: "Workflow Builder steps need a paid plan. Your workspace is on Free. The built-in workflow does the same job.",
				builderPlanUnknown:  "ChatKeeper can't see your plan, so it can't tell whether steps will work.",
				"needs_token":       "Workflow Builder steps need the App-Level Token.",
				"not_connected":     "Workflow Builder steps arrive over the live connection, and it is not open right now. ChatKeeper keeps trying.",
				builderAdd:          "Your app doesn't have ChatKeeper's steps yet.",
				builderAlmost:       "Almost ready. Add a ChatKeeper step to a workflow and run it once; ChatKeeper will confirm here.",
				builderReady:        "Use ChatKeeper as steps inside your own Fixture workflows.",
			}[c.state]
			p := &stepsPlugin{card: pluginapi.Capability{Key: c.state, Why: why, FixLabel: c.fix, FixURL: "/somewhere"}, note: c.note}
			if c.fix == "Open Workflow Builder" {
				p.card.FixURL = "https://example.com/builder"
			}
			card := a.builderCardFor(context.Background(), config.Entry{Plugin: p, Workspace: pluginapi.Workspace{ID: "fixture", WorkflowSteps: c.on}}, "csrf", "settings")
			lines := cardLines(t, card)
			text := strings.Join(lines, "\n")
			if n := renderedCardLines(t, browser, card); n > 8 {
				t.Errorf("%d rendered lines at 820px page width:\n%s", n, text)
			}
			if lines[0] != "Fixture Workflow Builder "+c.label {
				t.Errorf("title line %q", lines[0])
			}
			if card.Why == "" || !strings.Contains(text, card.Why) {
				t.Errorf("no reason on the card:\n%s", text)
			}
			if got := strings.Contains(text, "Run workflow steps"); got != c.wantSwitch {
				t.Errorf("switch shown=%v, want %v", got, c.wantSwitch)
			}
			if got := strings.Contains(text, "How to add a step (3 pictures)"); got != c.wantHow {
				t.Errorf("how-to shown=%v, want %v", got, c.wantHow)
			}
			if c.label == "● Ready" && !strings.Contains(text, "Steps you can add in Fixture: ") {
				t.Errorf("Ready does not list the steps:\n%s", text)
			}
			if c.label != "Off" && c.note != "" && !strings.Contains(text, "⚠ "+c.note) {
				t.Errorf("note missing:\n%s", text)
			}
			if c.label == "Almost ready" && !strings.Contains(text, "Check the app again") {
				t.Errorf("no way to look at the app again:\n%s", text)
			}
		})
	}
	// A platform without steps has no card.
	if card := a.builderCardFor(context.Background(), config.Entry{Plugin: guidePlugin{}, Workspace: pluginapi.Workspace{ID: "fixture"}}, "", ""); card != nil {
		t.Fatalf("card for a platform without steps: %+v", card)
	}
	var b strings.Builder
	if e := pages.ExecuteTemplate(&b, "builder", (*builderCard)(nil)); e != nil || b.Len() != 0 {
		t.Fatal(e, b.String())
	}
}

// From the card, through the update panel, to a first step run and Ready
// (the path of harness task T21), on a paid workspace with the token.
func TestBuilderCardFromPanelToReady(t *testing.T) {
	f := newWorkflowFixture(t, false, func(f *workflowFixture) {
		f.fake.Overrides["team.billing.info"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":true,"plan":"std"}`) }
	})
	login := httptest.NewRecorder()
	f.a.ServeHTTP(login, httptest.NewRequest("GET", "http://127.0.0.1/login?token=synthetic-launch", nil))
	cookie := login.Result().Cookies()[0]
	send := func(method, path string, v url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, r)
		return w
	}
	page := func(path string) string { return html.UnescapeString(visible(send("GET", path, nil).Body.String())) }
	await := func(path, want string) string {
		t.Helper()
		var got string
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			f.a.forgetFacts("fixture")
			if got = page(path); strings.Contains(got, want) {
				return got
			}
		}
		t.Fatalf("%s never showed %q:\n%s", path, want, got)
		return ""
	}
	// Paid, token, connected: the steps are still to be added. Never Ready.
	settings := await("/settings/", "Add the steps")
	if !strings.Contains(settings, "Your Slack app doesn't have ChatKeeper's steps yet.") || strings.Contains(settings, "● Ready") || strings.Contains(settings, "Run workflow steps") {
		t.Fatalf("settings card:\n%s", settings)
	}
	raw := send("GET", "/settings/builder?workspace=fixture", nil).Body.String()
	for _, want := range []string{"Update the ChatKeeper app", "function_runtime: remote", "org_deploy_enabled: true", "- function_executed", "functions:", "Open App Manifest", "Open Install App", "I saved the changes and reinstalled", `class="builder-update builder-confirm"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("panel lacks %q:\n%s", want, visible(raw))
		}
	}
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(raw)[1]
	// A run before the panel is finished is refused: steps are off.
	// Finishing the panel turns them on at that moment.
	if w := send("POST", "/settings/builder", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"steps_added"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(f.home, "config.yaml")); !strings.Contains(string(b), "workflow_steps: true") {
		t.Fatal("finishing the panel did not turn the steps on", string(b))
	}
	f.waitConnected()
	almost := await("/settings/builder?workspace=fixture", "Almost ready")
	if !strings.Contains(almost, "Add a ChatKeeper step to a workflow in Slack and run it once; ChatKeeper will confirm here.") || !strings.Contains(almost, "Run workflow steps") || strings.Contains(send("GET", "/settings/builder?workspace=fixture", nil).Body.String(), `value="steps_added"`) {
		t.Fatalf("almost ready:\n%s", almost)
	}
	// The first run without a message link: it is the proof all the same,
	// and the card repeats what Slack was told.
	if c := f.run(pluginapi.ActionArchiveThread, map[string]any{}); c.Method != "functions.completeError" {
		t.Fatal(c)
	}
	ready := await("/settings/", "● Ready")
	for _, want := range []string{"Use ChatKeeper as steps inside your own Slack workflows.", "Steps you can add in Slack: ", "Archive thread", "Open Workflow Builder", "How to add a step (3 pictures)", "⚠ Last run failed: the step has no message link. In Slack, edit the step → Message link → {} Insert a variable → Link to the message that was reacted to."} {
		if !strings.Contains(ready, want) {
			t.Fatalf("ready card lacks %q:\n%s", want, ready)
		}
	}
	// A run with a link clears the note.
	f.runAs("UOWNER", pluginapi.ActionSearchArchive, map[string]any{"query": "nothing"})
	if c := f.runAs("UOWNER", pluginapi.ActionArchiveThread, map[string]any{"message_link": "https://team.slack.com/archives/CFIXTURE/p1000000000000001"}); c.Method == "" {
		t.Fatal("no completion")
	}
	if got := await("/settings/", "● Ready"); strings.Contains(got, "Last run failed") {
		t.Fatalf("note stayed:\n%s", got)
	}
	// Turned off from the card, it says so and why; back on, Ready again.
	if w := send("POST", "/settings/builder", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"save"}, "return": {"settings"}}); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/settings/#builder-") {
		t.Fatal(w.Code, w.Header().Get("Location"))
	}
	if off := await("/settings/", "Workflow steps are off"); strings.Contains(off, "● Ready") {
		t.Fatalf("off:\n%s", off)
	}
	if w := send("POST", "/settings/builder", url.Values{"csrf": {csrf}, "workspace": {"fixture"}, "action": {"save"}, "enabled": {"true"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	f.waitConnected()
	await("/settings/", "● Ready")
	// A downgrade: Not available, with the reason.
	f.fake.Overrides["team.billing.info"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":true,"plan":"free"}`) }
	if w := send("POST", "/api/facts/refresh?workspace=fixture&kind=plan", url.Values{"csrf": {csrf}}); w.Code >= 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	if free := await("/settings/", "Not available"); !strings.Contains(free, "Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job.") {
		t.Fatalf("free:\n%s", free)
	}
}

// renderedCardLines uses the actual system font, CSS, and browser wrapping
// at the Integrations page's 820px maximum width. Each block can occupy
// several text baselines; controls on the same baseline count together.
func renderedCardLines(t *testing.T, ctx context.Context, c *builderCard) int {
	t.Helper()
	var body strings.Builder
	if err := pages.ExecuteTemplate(&body, "builder", c); err != nil {
		t.Fatal(err)
	}
	var css strings.Builder
	for _, path := range []string{"static/app.css", "static/css/builder.css"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		css.Write(b)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "<!doctype html><style>%s</style><main class=builder-page>%s</main>", css.String(), body.String())
	}))
	defer server.Close()
	var lines int
	err := chromedp.Do(ctx, chromedp.Navigate(server.URL), chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		var err error
		lines, err = chromedp.Evaluate[int](`(() => {
  let count = 0;
  for (const block of document.querySelector('.builder-card').children) {
   const tops = [];
   const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
   while (walker.nextNode()) {
    if (!walker.currentNode.textContent.trim()) continue;
    const range = document.createRange(); range.selectNodeContents(walker.currentNode);
    for (const rect of range.getClientRects()) {
     if (rect.width && rect.height && !tops.some(top => Math.abs(top - rect.top) < 10)) tops.push(rect.top);
    }
   }
   count += tops.length;
  }
  return count;
 })()`)(ctx, target)
		return err
	}))
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func TestBuilderRenderWithFakeFactsNeverCallsSlack(t *testing.T) {
	f, _, _ := newRulesFixture(t)
	send := f.session()
	// Isolate page reads from the independent capture worker's startup calls.
	if err := f.a.Manager.Pause("fixture"); err != nil {
		t.Fatal(err)
	}
	slack.SettleFacts()
	fake := pluginapitest.NewFakeFacts(pluginapitest.Fixture(pluginapi.PlanFree))
	useFakeFacts(t, f, fake)
	before := slackCalls(f)
	for _, path := range []string{"/settings/", "/settings/builder?workspace=fixture"} {
		send("GET", path, nil)
	}
	if got := slackCalls(f); !reflect.DeepEqual(got, before) {
		t.Fatalf("render called Slack: %v -> %v", before, got)
	}
	if fake.Count("Refresh") != 0 {
		t.Fatal("render refreshed facts")
	}
}
