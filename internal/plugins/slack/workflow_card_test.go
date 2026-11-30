package slack

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// cardFixture is a workspace whose plan was read, with a way to open and
// close its live connection and to let a step run arrive.
type cardFixture struct {
	t    *testing.T
	fake *slacktest.Server
	ws   pluginapi.Workspace
	env  pluginapi.Env
}

func newCardFixture(t *testing.T, plan string) *cardFixture {
	t.Helper()
	resetSnapshot(t)
	appAsksForPlan(t, true)
	t.Cleanup(func() { stepFailures.Range(func(k, _ any) bool { stepFailures.Delete(k); return true }) })
	fake := slacktest.New(t)
	bigWorkspace(fake)
	f := &cardFixture{t: t, fake: fake}
	f.ws, f.env = bigEnv(fake)
	settings, _ := json.Marshal(map[string]any{"team_id": "TFIXTURE", "app_id": "AFIXTURE"})
	f.ws.Settings = settings
	f.plan(plan)
	return f
}

// plan makes Slack answer with a plan and has ChatKeeper read it.
func (f *cardFixture) plan(plan string) {
	f.t.Helper()
	planOf(f.fake, `{"ok":true,"plan":"`+plan+`"}`)
	view(f.ws, f.env)
	refreshing.settle()
	if e := refresh(context.Background(), f.ws, f.env, pluginapi.FactPlan); e != nil {
		f.t.Fatal(e)
	}
}

func (f *cardFixture) key() string {
	return runtimeKey(f.env.Credentials["bot_token"], f.env.Credentials["app_token"])
}

// connect adds the App-Level Token and opens the live connection.
func (f *cardFixture) connect() {
	f.env.Credentials["app_token"] = "xapp-synthetic"
	s := &Session{appToken: "xapp-synthetic"}
	s.live.set(true, "")
	liveConnections.Store(f.key(), s)
}

func (f *cardFixture) card() (pluginapi.Capability, pluginapi.AppUpdate, string) {
	return Plugin{}.StepsCard(context.Background(), f.ws, f.env)
}

func (f *cardFixture) state(want string) pluginapi.Capability {
	f.t.Helper()
	card, _, _ := f.card()
	if card.Key != want {
		f.t.Fatalf("card %q (%s), want %q", card.Key, card.Why, want)
	}
	if card.Why == "" {
		f.t.Fatalf("%s gives no reason", want)
	}
	// The capability report on Home never says more than the card.
	if c, _ := capability(capabilities(context.Background(), f.ws, f.env), capSteps); (c.State == pluginapi.CapabilityOK) != (want == stepsReady) {
		f.t.Fatalf("capability %+v beside card %s", c, want)
	}
	return card
}

func (f *cardFixture) added() {
	f.t.Helper()
	if e := (Plugin{}).StepsAdded(context.Background(), f.ws, f.env); e != nil {
		f.t.Fatal(e)
	}
}

// The states of the card, in the order a person meets them (design 2.6).
func TestStepsCardStates(t *testing.T) {
	f := newCardFixture(t, "free")
	if c := f.state(stepsNotAvailable); c.Why != "Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job." || c.FixLabel != "Open Workflow" || c.FixURL != "/workflow?workspace=fixture" {
		t.Fatalf("free: %+v", c)
	}
	// A token changes nothing on Free.
	f.connect()
	f.state(stepsNotAvailable)

	f = newCardFixture(t, "std")
	if c := f.state(stepsNeedToken); c.Why != "Workflow Builder steps need the App-Level Token." || c.FixLabel != "Add it" || !strings.HasPrefix(c.FixURL, "/settings/connect?") {
		t.Fatalf("no token: %+v", c)
	}
	// The token without an open connection is not enough either.
	f.env.Credentials["app_token"] = "xapp-synthetic"
	if c := f.state(stepsNotConnected); !strings.Contains(c.Why, "live connection") {
		t.Fatalf("not connected: %+v", c)
	}

	// Paid, token, connected: the app still has to carry the steps. Not
	// Ready, whatever the switch says.
	f.connect()
	for _, on := range []bool{false, true} {
		f.ws.WorkflowSteps = on
		if c := f.state(stepsAdd); c.Why != "Your Slack app doesn't have ChatKeeper's steps yet." || c.FixLabel != "Update the app in Slack" {
			t.Fatalf("steps on=%v: %+v", on, c)
		}
	}
	_, update, _ := f.card()
	lines := strings.Join(update.Lines, "\n")
	for _, want := range []string{"functions:", "function_runtime: remote", "org_deploy_enabled: true", "- function_executed", "interactivity:", "  " + pluginapi.ActionArchiveThread + ":"} {
		if !strings.Contains(lines, want) {
			t.Errorf("the panel lacks %q:\n%s", want, lines)
		}
	}
	if !strings.Contains(update.FullManifest, "functions:") || update.EditURL == "" || update.InstallURL == "" {
		t.Errorf("panel links: %q %q", update.EditURL, update.InstallURL)
	}

	// The person finishes the panel.
	f.added()
	if c := f.state(stepsAlmost); c.Why != "Almost ready. Add a ChatKeeper step to a workflow in Slack and run it once; ChatKeeper will confirm here." || c.FixLabel != "Open Workflow Builder" || c.FixURL != "https://app.slack.com/workflow-builder/TFIXTURE" {
		t.Fatalf("almost: %+v", c)
	}
	if _, _, note := f.card(); note != "" {
		t.Fatalf("note before anything ran: %q", note)
	}

	// The first function_executed is the proof.
	executedSteps.Store(f.key(), true)
	if c := f.state(stepsReady); c.Why != "Use ChatKeeper as steps inside your own Slack workflows." {
		t.Fatalf("ready: %+v", c)
	}

	// It is kept: a restart (nothing seen by the new process yet) and a
	// changed channel list (the workspace's facts are dropped) leave it.
	executedSteps.Delete(f.key())
	_ = f.env.Facts.Forget(f.ws.ID)
	f.plan("std")
	f.state(stepsReady)

	// A lost connection says so, and comes back.
	liveConnections.Delete(f.key())
	f.state(stepsNotConnected)
	f.connect()
	f.state(stepsReady)

	// New tokens have to show their own first run.
	old := f.env.Credentials["app_token"]
	f.env.Credentials["app_token"] = "xapp-synthetic-rotated"
	s := &Session{appToken: "xapp-synthetic-rotated"}
	s.live.set(true, "")
	liveConnections.Store(f.key(), s)
	f.state(stepsAlmost)
	f.env.Credentials["app_token"] = old
	f.connect()
	executedSteps.Store(f.key(), true)
	f.state(stepsReady)

	// A downgrade to Free.
	f.plan("free")
	f.state(stepsNotAvailable)
	f.plan("std")
	f.state(stepsReady)
}

// A ChatKeeper update that changes the steps returns the card to "Add the
// steps", and the panel lists only what changed.
func TestStepsCardChangedStepList(t *testing.T) {
	f := newCardFixture(t, "std")
	f.connect()
	f.added()
	executedSteps.Store(f.key(), true)
	f.state(stepsReady)

	// The next version: one step gains an input, one step is new.
	executedSteps.Delete(f.key())
	current := stepsNow
	t.Cleanup(func() { stepsNow = current })
	next := slices.Clone(pluginapi.Actions())
	next[0].Inputs = append(slices.Clone(next[0].Inputs), pluginapi.ActionParam{Name: "note", Type: pluginapi.ParamText, Title: "Note", Description: "A note."})
	next = append(next, pluginapi.ActionSpec{ID: "pin_thread", Title: "Pin thread", Description: "Pins the thread."})
	stepsNow = func() []string { return stepLines(AppManifest, WorkflowManifest(next)) }

	c := f.state(stepsAdd)
	if !strings.Contains(c.Why, "changed its steps") {
		t.Fatalf("why: %q", c.Why)
	}
	_, update, _ := f.card()
	got := strings.Join(update.Lines, "\n")
	for _, want := range []string{"# Under functions, add or replace:", "  " + next[0].ID + ":", "      note:", "  pin_thread:"} {
		if !strings.Contains(got, want) {
			t.Errorf("changed lines lack %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"function_runtime", "org_deploy_enabled", "- function_executed", "interactivity", "functions:", "  " + next[1].ID + ":"} {
		if strings.Contains(got, not) {
			t.Errorf("changed lines repeat %q, which the app already has:\n%s", not, got)
		}
	}
	// A run of an old step proves nothing about the new list.
	executedSteps.Store(f.key(), true)
	f.state(stepsAdd)
	f.added()
	f.state(stepsAlmost)
	executedSteps.Store(f.key(), true)
	f.state(stepsReady)

	// A version that only takes a step away needs no update.
	executedSteps.Delete(f.key())
	fewer := next[:len(next)-1]
	stepsNow = func() []string { return stepLines(AppManifest, WorkflowManifest(fewer)) }
	f.state(stepsReady)
}

// An app that got its steps by hand, before the card existed: the first run
// is proof enough.
func TestStepsCardFirstRunWithoutThePanel(t *testing.T) {
	f := newCardFixture(t, "std")
	f.connect()
	f.ws.WorkflowSteps = true
	f.state(stepsAdd)
	executedSteps.Store(f.key(), true)
	f.state(stepsReady)
}

// Nothing arrived ten minutes after the panel: the card says what to check.
func TestStepsCardQuietAfterTenMinutes(t *testing.T) {
	f := newCardFixture(t, "std")
	f.connect()
	f.added()
	rec, _ := stepsOf(f.ws, f.env)
	rec.AddedAt = time.Now().Add(-stepsQuiet - time.Minute)
	if e := saveSteps(f.ws, f.env, rec); e != nil {
		t.Fatal(e)
	}
	f.state(stepsAlmost)
	if _, _, note := f.card(); note != "Nothing arrived yet. In Slack, check that the step is from ChatKeeper and the workflow is published." {
		t.Fatalf("note %q", note)
	}
}

// A step without a message link: the same sentence in Slack and on the card,
// gone again after a run that has one.
func TestStepsCardMessageLinkFailure(t *testing.T) {
	f := newCardFixture(t, "std")
	f.connect()
	f.added()
	s := &Session{client: NewClient(f.env.Credentials["bot_token"], f.env.HTTP), team: "TFIXTURE", appToken: f.env.Credentials["app_token"], actions: dispatcher(func(pluginapi.ActionRequest, pluginapi.ActionComplete) {})}
	run := func(execution string, inputs map[string]any) {
		ev := exportStep(execution)
		ev["inputs"] = inputs
		s.functionExecuted(context.Background(), ev)
	}
	const fix = "In Slack, edit the step → Message link → {} Insert a variable → Link to message."
	run("FxNoLink", map[string]any{"user_id": "UOWNER"})
	said := ""
	for _, c := range f.fake.Completions() {
		if c.Method == "functions.completeError" {
			said, _ = c.Body["error"].(string)
		}
	}
	if said != "ChatKeeper: The step has no message link. "+fix {
		t.Fatalf("Slack was told %q", said)
	}
	executedSteps.Store(f.key(), true)
	f.state(stepsReady)
	if _, _, note := f.card(); note != "Last run failed: the step has no message link. "+fix {
		t.Fatalf("card note %q", note)
	}
	run("FxBadLink", map[string]any{"user_id": "UOWNER", "message_link": "https://example.com/x"})
	if _, _, note := f.card(); note != "Last run failed: the step's message link is not a Slack message link. "+fix {
		t.Fatalf("card note %q", note)
	}
	run("FxGood", exportStep("FxGood")["inputs"].(map[string]any))
	if _, _, note := f.card(); note != "" {
		t.Fatalf("note after a good run: %q", note)
	}
}

type dispatcher func(pluginapi.ActionRequest, pluginapi.ActionComplete)

func (d dispatcher) Dispatch(req pluginapi.ActionRequest, complete pluginapi.ActionComplete) {
	d(req, complete)
}
