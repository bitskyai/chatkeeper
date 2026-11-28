package slack

import (
	"strings"
	"testing"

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
