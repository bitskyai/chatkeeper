package slack

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"go.yaml.in/yaml/v3"
)

func TestWorkflowManifestDeclaresTypedOutputs(t *testing.T) {
	m := Plugin{}.ActionSetup(pluginapi.Actions()).Manifest
	for _, want := range []string{"function_runtime: remote", "org_deploy_enabled: true", "- function_executed", "  export_thread:", "  save_thread_file:", "thread_json:", "participants:\n          type: array", "items:\n            type: slack#/types/user_id", "truncated:\n          type: boolean", "enum:\n            - \"all\"", "root_ts:\n          type: slack#/types/message_ts"} {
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
		outs := fn["output_parameters"].(map[string]any)["properties"].(map[string]any)
		for name, p := range outs {
			if p.(map[string]any)["type"] == "object" {
				t.Fatal("Workflow Builder cannot use object outputs", id, name)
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

// A full step pool answers "busy" from a bounded goroutine instead of
// queueing without limit or blocking the reader.
func TestSpawnStepRejectsWhenOverloaded(t *testing.T) {
	fake := slacktest.New(t)
	s := &Session{client: NewClient("xoxb-synthetic", fake.Client()), team: "TFIXTURE", actions: recordDispatch{make(chan pluginapi.ActionRequest, 1)}}
	s.initSteps()
	for i := 0; i < maxStepJobs; i++ {
		s.steps <- struct{}{}
	}
	ev := pluginapi.Message{"type": "function_executed", "function": map[string]any{"callback_id": pluginapi.ActionSearchArchive}, "inputs": map[string]any{"query": "x"}, "function_execution_id": "FxBusy", "bot_access_token": "xwfp-synthetic"}
	s.spawnStep(context.Background(), ev)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, c := range fake.Completions() {
			if c.Body["function_execution_id"] == "FxBusy" {
				if c.Method != "functions.completeError" || !strings.Contains(fmt.Sprint(c.Body["error"]), "busy") {
					t.Fatal(c.Method, c.Body)
				}
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("overloaded step never answered")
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
