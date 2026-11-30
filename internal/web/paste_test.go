package web

import (
	"context"
	"encoding/json"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi/pluginapitest"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSortPastedCredentials(t *testing.T) {
	slots := []pluginapi.CredentialSlot{{Key: "reader", Prefix: "read-"}, {Key: "writer", Prefix: "write-"}}
	got, err := sortPastedCredentials("write-synthetic\nread-synthetic", slots)
	if err != nil || got["reader"] != "read-synthetic" || got["writer"] != "write-synthetic" {
		t.Fatal("tokens not sorted")
	}
	for _, in := range []string{"", "unknown-synthetic", "read-a read-b", "read-"} {
		if _, err := sortPastedCredentials(in, slots); err == nil {
			t.Errorf("accepted invalid/ambiguous input")
		}
	}
}

func TestSortPastedCredentialsFromPageText(t *testing.T) {
	slots := []pluginapi.CredentialSlot{{Key: "bot", Prefix: "xoxb-"}, {Key: "user", Prefix: "xoxp-"}, {Key: "app", Prefix: "xapp-"}}
	for _, input := range []string{
		"User OAuth Token: (xoxp-synthetic)",
		"OAuth & Permissions\nUser OAuth Token\nxoxp-synthetic\nBot User OAuth Token\nxoxb-synthetic\nApp Token: xapp-synthetic.",
		"xapp-synthetic, xoxb-synthetic; xoxp-synthetic xoxp-synthetic",
	} {
		got, err := sortPastedCredentials(input, slots)
		if err != nil || got["user"] != "xoxp-synthetic" || (strings.Contains(input, "xoxb-synthetic") && got["bot"] != "xoxb-synthetic") || (strings.Contains(input, "xapp-synthetic") && got["app"] != "xapp-synthetic") {
			t.Fatalf("page paste: %v %v", got, err)
		}
	}
	if _, err := sortPastedCredentials("User xoxp-one and xoxp-two", slots); err == nil {
		t.Fatal("conflicting tokens accepted")
	}
}

func TestPasteNewerCheckWins(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	step := pluginapi.SetupStep{CredentialSlots: []pluginapi.CredentialSlot{{Key: "reader", Prefix: "read-"}}, Test: func(_ context.Context, _ pluginapi.SetupState, _ json.RawMessage, env pluginapi.Env) (pluginapi.StepResult, error) {
		if env.Credentials["reader"] == "read-old" {
			close(started)
			<-release
		}
		return pluginapi.StepResult{OK: true}, nil
	}}
	z := &wizard{Credentials: pluginapi.Credentials{}, References: map[string]string{}, Data: pluginapi.SetupState{}}
	a := &App{}
	request := func(value string) *httptest.ResponseRecorder {
		form := url.Values{"paste": {value}}
		r := httptest.NewRequest("POST", "/setup/step", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		_ = r.ParseForm()
		w := httptest.NewRecorder()
		z.mu.Lock()
		defer z.mu.Unlock()
		a.checkPastedCredentials(w, r, z, step)
		return w
	}
	old := make(chan *httptest.ResponseRecorder, 1)
	go func() { old <- request("read-old") }()
	<-started
	newer := request("read-new")
	close(release)
	previous := <-old
	if newer.Code != 200 || previous.Code != 409 || z.Credentials["reader"] != "read-new" {
		t.Fatal("stale check replaced a newer credential")
	}
}

type stubUpdater struct{}

// AppUpdate lacks one line while the plan is asked for, and nothing otherwise.
func (stubUpdater) AppUpdate(_ context.Context, _ pluginapi.Workspace, _ pluginapi.Env, want []string) pluginapi.AppUpdate {
	if len(want) == 0 {
		return pluginapi.AppUpdate{}
	}
	return pluginapi.AppUpdate{Lines: []string{"# Under permissions, add:", "      - plan:read"}, FullManifest: "everything", EditURL: "https://platform.example/edit", InstallURL: "https://platform.example/install"}
}

// The block under the token fields reads stored facts only. A page view
// asks for nothing to be read again; a paste does, once per kind.
func TestConnectReportReadsStoredFactsOnly(t *testing.T) {
	facts := pluginapitest.Fixture(pluginapi.PlanFree)
	facts.Capabilities = []pluginapi.Capability{{Key: "builder_steps", State: pluginapi.CapabilityUnavailable, Why: "Steps need a paid plan."}}
	fake := pluginapitest.NewFakeFacts(facts)
	a := &App{}
	src := factSource{ws: pluginapi.Workspace{ID: setupWorkspace + ":report"}, reader: fake}
	read := func() pluginapi.WorkspaceFacts { return fake.Facts(context.Background(), src.ws, src.env) }

	rep := a.buildReport(context.Background(), "Fixture", src, stubUpdater{}, false, read)
	if fake.Count("Refresh") != 0 || fake.Count("Facts") != 1 {
		t.Fatalf("a page view made %+v", fake.Calls())
	}
	if rep.Plan.Name != "Free" || len(rep.Capabilities) != 1 || rep.Update != nil {
		t.Fatalf("%+v", rep)
	}
	if html := renderReport(rep); !strings.Contains(html, "Your Fixture plan: <strong>Free</strong>") || strings.Contains(html, "Update the ChatKeeper app") {
		t.Fatalf("report: %s", html)
	}

	fake.Reset()
	a.buildReport(context.Background(), "Fixture", src, stubUpdater{}, true, read)
	var calls []string
	for _, c := range fake.Calls() {
		calls = append(calls, c.Method+" "+string(c.Kind))
	}
	if got := strings.Join(calls, ", "); got != "Refresh identity, Refresh plan, Refresh admin, Facts " {
		t.Fatalf("a paste made %q", got)
	}

	// A plan ChatKeeper cannot see is said, with the panel that fixes it.
	fake.Set(src.ws.ID, pluginapitest.Fixture(pluginapi.PlanUnknown))
	rep = a.buildReport(context.Background(), "Fixture", src, stubUpdater{}, false, read)
	if rep.Update == nil || !rep.PlanHidden {
		t.Fatalf("%+v", rep)
	}
	html := renderReport(rep)
	for _, want := range []string{"ChatKeeper can't see your Fixture plan yet. Update the app in Fixture", "<code>      - plan:read</code>", "Under permissions, add:", `href="https://platform.example/edit"`, `data-want="plan"`, "Check again"} {
		if !strings.Contains(html, want) {
			t.Errorf("report lacks %q:\n%s", want, html)
		}
	}
	if strings.Contains(html, "Your Fixture plan") {
		t.Fatal("an unknown plan is named")
	}
	// A plugin with no facts and no panel shows nothing.
	if html := renderReport(a.buildReport(context.Background(), "Fixture", factSource{}, nil, true, read)); html != "" {
		t.Fatalf("%q", html)
	}
}

// The update panel renders nothing when no line is missing, and never
// promises how many clicks it takes or what happens to tokens.
func TestAppUpdatePanelSaysOnlyWhatIsMissing(t *testing.T) {
	var b strings.Builder
	if err := pages.ExecuteTemplate(&b, "app-update", pluginapi.AppUpdate{FullManifest: "everything", EditURL: "https://platform.example/edit"}); err != nil || b.String() != "" {
		t.Fatalf("%v %q", err, b.String())
	}
	if err := pages.ExecuteTemplate(&b, "app-update", stubUpdater{}.AppUpdate(context.Background(), pluginapi.Workspace{}, pluginapi.Env{}, []string{pluginapi.WantPlan})); err != nil {
		t.Fatal(err)
	}
	html := b.String()
	if strings.Count(html, `class="app-update-line"`) != 1 || strings.Count(html, `class="app-update-where"`) != 1 {
		t.Fatalf("lines: %s", html)
	}
	for _, never := range []string{"one click", "tokens stay the same", "Slack"} {
		if strings.Contains(html, never) {
			t.Errorf("the panel says %q", never)
		}
	}
}
