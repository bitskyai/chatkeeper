package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"go.yaml.in/yaml/v3"
)

func TestWorkflowManifestDeclaresTypedOutputs(t *testing.T) {
	m := Plugin{}.ActionSetup(pluginapi.Actions()).Manifest
	for _, want := range []string{"function_runtime: remote", "org_deploy_enabled: true", "- function_executed", "  export_thread:", "  save_thread_file:", "thread_json:", "participants:\n        type: array", "items:\n          type: slack#/types/user_id", "truncated:\n        type: boolean", "enum:\n          - \"all\"", "root_ts:\n        type: slack#/types/message_ts", "user_id:\n        type: slack#/types/user_id"} {
		if !strings.Contains(m, want) {
			t.Fatalf("manifest missing %q", want)
		}
	}
}

func TestWorkflowManifestIsValidYAML(t *testing.T) {
	var doc map[string]any
	if e := yaml.Unmarshal([]byte(WorkflowManifest(pluginapi.Actions())), &doc); e != nil {
		t.Fatal(e)
	}
	fns, _ := doc["functions"].(map[string]any)
	if len(fns) != len(pluginapi.Actions()) {
		t.Fatal("functions", len(fns))
	}
	for id, v := range fns {
		fn := v.(map[string]any)
		if len(id) > 100 || len(fn["title"].(string)) > 255 {
			t.Fatal("manifest limits", id)
		}
		outs := fn["output_parameters"].(map[string]any)
		for name, p := range outs {
			if p.(map[string]any)["type"] == "object" {
				t.Fatal("Workflow Builder cannot use object outputs", id, name)
			}
		}
	}
}

// Slack's apps.manifest.validate takes a function's parameters as a map from
// name to definition (with is_required), and rejects the coded-SDK
// {properties, required} shape with "missing required field: type" at
// /functions/<id>/input_parameters/properties. Verified live, November 2026.
func TestWorkflowManifestParameterShape(t *testing.T) {
	var doc struct {
		Functions map[string]struct {
			Input  map[string]map[string]any `yaml:"input_parameters"`
			Output map[string]map[string]any `yaml:"output_parameters"`
		} `yaml:"functions"`
	}
	acts := pluginapi.Actions()
	if e := yaml.Unmarshal([]byte(WorkflowManifest(acts)), &doc); e != nil {
		t.Fatal(e)
	}
	for _, a := range acts {
		fn := doc.Functions[a.ID]
		for _, side := range []struct {
			got  map[string]map[string]any
			want []pluginapi.ActionParam
		}{{fn.Input, a.Inputs}, {fn.Output, a.Outputs}} {
			if _, bad := side.got["properties"]; bad {
				t.Fatalf("%s: parameters nested under properties", a.ID)
			}
			if _, bad := side.got["required"]; bad {
				t.Fatalf("%s: required list instead of is_required", a.ID)
			}
			if len(side.got) != len(side.want) {
				t.Fatalf("%s: %d parameters, want %d", a.ID, len(side.got), len(side.want))
			}
			for _, p := range side.want {
				def, ok := side.got[p.Name]
				if !ok || def["type"] != stepTypes[p.Type] {
					t.Fatalf("%s.%s: %v", a.ID, p.Name, def)
				}
				if req, _ := def["is_required"].(bool); req != p.Required {
					t.Fatalf("%s.%s: is_required %v, want %v", a.ID, p.Name, def["is_required"], p.Required)
				}
			}
		}
	}
}

func TestThreadFromLink(t *testing.T) {
	for raw, want := range map[string][3]string{
		"https://team.slack.com/archives/CFIXTURE/p1000000000000001":                                            {"CFIXTURE", "1000000000.000001", ""},
		"<https://team.slack.com/archives/CFIXTURE/p1000000001000002?thread_ts=1000000000.000001&cid=CFIXTURE>": {"CFIXTURE", "1000000001.000002", "1000000000.000001"},
	} {
		c, ts, root, ok := threadFromLink(raw)
		if !ok || [3]string{c, ts, root} != want {
			t.Fatal(raw, c, ts, root, ok)
		}
	}
	for _, bad := range []string{"http://team.slack.com/archives/CFIXTURE/p1000000000000001", "https://evil.example/archives/CFIXTURE/p1000000000000001", "https://u:p@team.slack.com/archives/CFIXTURE/p1000000000000001", "not a link"} {
		if _, _, _, ok := threadFromLink(bad); ok {
			t.Fatal("accepted", bad)
		}
	}
}

type recordDispatch struct{ reqs chan pluginapi.ActionRequest }

func (d recordDispatch) Dispatch(r pluginapi.ActionRequest, _ pluginapi.ActionComplete) { d.reqs <- r }

// A full step pool answers every acknowledged step "busy" through the
// shared busy queue: none is dropped, and the reader never blocks on Slack.
func TestSpawnStepRejectsWhenOverloaded(t *testing.T) {
	fake := slacktest.New(t)
	release := fake.Hold("functions.completeError")
	defer release()
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", actions: recordDispatch{make(chan pluginapi.ActionRequest, 1)}}
	s.initSteps()
	for i := 0; i < maxStepJobs; i++ {
		s.steps <- struct{}{}
	}
	const n = 50
	started := time.Now()
	for i := 0; i < n; i++ {
		ev := pluginapi.Message{"type": "function_executed", "function": map[string]any{"callback_id": pluginapi.ActionSearchArchive}, "inputs": map[string]any{"query": "x"}, "function_execution_id": fmt.Sprintf("FxBusy%d", i), "bot_access_token": "xwfp-synthetic"}
		s.spawnStep(context.Background(), ev)
	}
	if time.Since(started) > time.Second {
		t.Fatal("reader blocked while Slack was slow")
	}
	release()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		seen := map[any]bool{}
		for _, c := range fake.Completions() {
			if c.Method != "functions.completeError" || !strings.Contains(fmt.Sprint(c.Body["error"]), "busy") || c.Token != "xwfp-synthetic" {
				t.Fatal(c.Method, c.Body)
			}
			seen[c.Body["function_execution_id"]] = true
		}
		if len(seen) == n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("overloaded steps were dropped", len(fake.Completions()))
}

// The Person input is passed only as Actor; Slack's function_executed event
// carries no trusted identity, so VerifiedActor stays empty.
func TestFunctionExecutedNeverTrustsPersonInput(t *testing.T) {
	fake := slacktest.New(t)
	d := recordDispatch{make(chan pluginapi.ActionRequest, 1)}
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", actions: d}
	s.functionExecuted(context.Background(), pluginapi.Message{"function": map[string]any{"callback_id": pluginapi.ActionDeleteThread}, "inputs": map[string]any{"message_link": "https://team.slack.com/archives/CFIXTURE/p1000000000000001?thread_ts=1000000000.000001", "user_id": "UOWNER", "verified_actor": "UOWNER"}, "function_execution_id": "Fx1", "user": map[string]any{"id": "UOWNER"}})
	r := <-d.reqs
	if r.Actor != "UOWNER" || r.VerifiedActor != "" || r.Access == nil {
		t.Fatal("request", r.Actor, r.VerifiedActor)
	}
}

func TestWorkflowManifestEnablesInteractivity(t *testing.T) {
	if !strings.Contains(WorkflowManifest(pluginapi.Actions()), "  interactivity:\n    is_enabled: true\n") {
		t.Fatal("confirmation buttons need interactivity")
	}
}

// confirmDispatch asks for a confirmation until a verified person is set.
type confirmDispatch struct{ reqs chan pluginapi.ActionRequest }

func (d confirmDispatch) Dispatch(r pluginapi.ActionRequest, complete pluginapi.ActionComplete) {
	d.reqs <- r
	if r.VerifiedActor == "" {
		complete(context.Background(), pluginapi.ActionResult{}, &pluginapi.ConfirmError{Prompt: "export this thread"})
		return
	}
	complete(context.Background(), pluginapi.ActionResult{Outputs: map[string]any{"title": "ok"}}, nil)
}

// restartPending forgets in-memory confirmations and approvals, as a
// process exit does.
func restartPending(t *testing.T) {
	t.Helper()
	pending.Lock()
	for _, p := range pending.m {
		p.timer.Stop()
	}
	pending.m, pending.recovered = map[string]*pendingStep{}, map[string]bool{}
	pending.Unlock()
	approvals.Lock()
	approvals.m = map[string]time.Time{}
	approvals.Unlock()
}

func lastConfirmation(t *testing.T, fake *slacktest.Server) (nonce, ts string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		posts := fake.Posts()
		for i := len(posts) - 1; i >= 0; i-- {
			if posts[i].Method != "chat.postMessage" {
				continue
			}
			b, _ := json.Marshal(posts[i].Body["blocks"])
			if m := regexp.MustCompile(`"value":"([0-9a-f]{32})"`).FindStringSubmatch(string(b)); m != nil {
				return m[1], fmt.Sprintf("2000000000.%06d", i+1)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no confirmation sent")
	return "", ""
}

func waitCompletion(t *testing.T, fake *slacktest.Server, execution string) slacktest.Completion {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, c := range fake.Completions() {
			if c.Body["function_execution_id"] == execution {
				return c
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("step never completed", execution)
	return slacktest.Completion{}
}

// A restart in the middle of a confirmation keeps it: the saved record
// (0600, no tokens) comes back with its timer, the person's click still runs
// the step, and a confirmation that expired meanwhile fails its step and its
// message says so.
func TestPendingConfirmationSurvivesRestart(t *testing.T) {
	restartPending(t)
	t.Cleanup(func() { restartPending(t); now = time.Now })
	fake := slacktest.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	d := confirmDispatch{make(chan pluginapi.ActionRequest, 8)}
	session := func() *Session {
		return &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", actions: d, stateDir: dir}
	}
	step := func(s *Session, execution string) {
		s.functionExecuted(context.Background(), pluginapi.Message{"function": map[string]any{"callback_id": pluginapi.ActionExportThread}, "inputs": map[string]any{"message_link": "https://team.slack.com/archives/CFIXTURE/p1000000000000001?thread_ts=1000000000.000001", "user_id": "UOWNER", "format": "markdown"}, "function_execution_id": execution, "workflow_execution_id": "Wx" + execution, "bot_access_token": "xwfp-synthetic"})
	}
	step(session(), "FxRestart")
	nonce, ts := lastConfirmation(t, fake)
	file := filepath.Join(dir, pendingFile)
	b, e := os.ReadFile(file)
	if e != nil || !strings.Contains(string(b), "FxRestart") || !strings.Contains(string(b), ts) || strings.Contains(string(b), "xwfp-") || strings.Contains(string(b), "xoxb-") {
		t.Fatal("pending confirmation not saved safely", e, string(b))
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o600 {
		t.Fatal("pending file mode", st.Mode())
	}

	restartPending(t)
	s := session()
	s.recoverPending(context.Background())
	click, _ := json.Marshal(map[string]any{"type": "block_actions", "team": map[string]any{"id": "TFIXTURE"}, "user": map[string]any{"id": "UOWNER"}, "container": map[string]any{"channel_id": "DFIXTURE", "message_ts": ts}, "actions": []any{map[string]any{"action_id": confirmAction, "value": nonce}}})
	s.interaction(context.Background(), click)
	c := waitCompletion(t, fake, "FxRestart")
	if c.Method != "functions.completeSuccess" || c.Token != "xoxb-synthetic" {
		t.Fatal("recovered confirmation", c.Method, c.Body)
	}
	var last pluginapi.ActionRequest
	for len(d.reqs) > 0 {
		last = <-d.reqs
	}
	if last.VerifiedActor != "UOWNER" || last.Format != "markdown" || last.Thread.RootTS != "1000000000.000001" || last.Access == nil {
		t.Fatal("recovered request", last)
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "FxRestart") {
		t.Fatal("finished confirmation still saved")
	}

	// Expired while ChatKeeper was down.
	step(s, "FxExpired")
	if n, _ := lastConfirmation(t, fake); n == nonce {
		t.Fatal("no new confirmation for another workflow run")
	}
	restartPending(t)
	now = func() time.Time { return time.Now().Add(confirmWait + time.Minute) }
	session().recoverPending(context.Background())
	c = waitCompletion(t, fake, "FxExpired")
	if c.Method != "functions.completeError" || !strings.Contains(fmt.Sprint(c.Body["error"]), "expired") {
		t.Fatal("expired confirmation", c.Method, c.Body)
	}
	updated := false
	for _, p := range fake.Posts() {
		updated = updated || p.Method == "chat.update" && strings.Contains(fmt.Sprint(p.Body["text"]), "expired")
	}
	if !updated {
		t.Fatal("expired confirmation message not updated")
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "FxExpired") {
		t.Fatal("expired confirmation still saved")
	}
}

// Every step that can need a confirmation names its confirmer through a
// user_id input, so none can only ever fail authorization.
func TestEveryStepHasUserID(t *testing.T) {
	acts := pluginapi.Actions()
	var doc struct {
		Functions map[string]struct {
			Input map[string]any `yaml:"input_parameters"`
		} `yaml:"functions"`
	}
	if e := yaml.Unmarshal([]byte(WorkflowManifest(acts)), &doc); e != nil {
		t.Fatal(e)
	}
	for _, a := range acts {
		has := false
		for _, in := range a.Inputs {
			has = has || in.Name == "user_id"
		}
		if !has {
			t.Errorf("step %s has no user_id input", a.ID)
		}
		if _, ok := doc.Functions[a.ID].Input["user_id"]; !ok {
			t.Errorf("manifest step %s has no user_id", a.ID)
		}
	}
}
