package slack

import (
	"bytes"
	"image"
	_ "image/png"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"go.yaml.in/yaml/v3"
)

func TestGuide(t *testing.T) {
	extra := append(append([]string{HelpUserScopes}, cleanupHelp...), Plugin{}.ActionSetup(pluginapi.Actions()).Help...)
	for _, l := range AppLinks("TFIXTURE", "AFIXTURE") {
		extra = append(extra, l.Help)
	}
	if e := pluginapi.ValidateGuide(Plugin{}, extra...); e != nil {
		t.Fatal(e)
	}
	keys := map[string]bool{}
	for _, topic := range (Plugin{}).HelpTopics() {
		keys[topic.Key] = true
	}
	// Every action done on Slack's own pages has a "?".
	for _, k := range []string{HelpCreateApp, HelpInstallApp, HelpCopyBotToken, HelpBotScopes, HelpUserScopes, HelpCopyUserToken, HelpAppToken, HelpSocketMode, HelpInviteBot, HelpFindAdmin, HelpWorkflowEnable, HelpWorkflowNew, HelpWorkflowAddStep, HelpWorkflowConfirm, HelpWorkflowOutputs, HelpWorkflowPublish} {
		if !keys[k] {
			t.Errorf("missing help topic %s", k)
		}
	}
	// Every step that sends the user to Slack carries help.
	for _, s := range (Plugin{}).SetupFlow() {
		if s.ID != "ready" && s.ID != "trigger" && len(s.Help) == 0 {
			t.Errorf("step %s has no help", s.ID)
		}
		for _, l := range s.Links {
			if l.Help == "" {
				t.Errorf("link %q has no help", l.Label)
			}
		}
	}
	for _, l := range append(AppLinks("TFIXTURE", "AFIXTURE"), AppLinks("", "")...) {
		if l.Help == "" {
			t.Errorf("link %q has no help", l.Label)
		}
	}
}

// Every bundled image is used, decodes, stays small and has alt text; the
// whole set stays under 1.5 MB.
func TestHelpImages(t *testing.T) {
	used := map[string]string{}
	for _, topic := range (Plugin{}).HelpTopics() {
		for _, img := range topic.Images() {
			used[img.Image] = img.Alt
		}
	}
	total := int64(0)
	assets := Plugin{}.HelpAssets()
	names, _ := fs.Glob(assets, "*.png")
	for _, name := range names {
		b, e := fs.ReadFile(assets, name)
		if e != nil {
			t.Fatal(e)
		}
		total += int64(len(b))
		if _, ok := used[name]; !ok {
			t.Errorf("%s is not used by any help topic", name)
		}
		cfg, _, e := image.DecodeConfig(bytes.NewReader(b))
		if e != nil || cfg.Width < 300 || cfg.Width > 1400 {
			t.Errorf("%s: want a PNG 300-1400 px wide, got %v %v", name, cfg.Width, e)
		}
		if len(b) > 200<<10 {
			t.Errorf("%s: %d bytes, compress it", name, len(b))
		}
	}
	if len(names) != len(used) {
		t.Errorf("%d images bundled, %d referenced", len(names), len(used))
	}
	if total > 1500<<10 {
		t.Errorf("help images total %d bytes, want < 1.5 MB", total)
	}
}

// The permission summary cannot drift from the manifest: every scope the
// manifest requests or setup checks has a plain-language reason, and every bot
// scope listed in the summary is in the manifest.
func TestPermissionsCoverManifest(t *testing.T) {
	var m struct {
		OAuth struct {
			Scopes struct{ Bot, User []string }
		} `yaml:"oauth_config"`
	}
	if e := yaml.Unmarshal([]byte(AppManifest), &m); e != nil {
		t.Fatal(e)
	}
	manifest := map[string]bool{}
	for _, s := range m.OAuth.Scopes.Bot {
		manifest[s] = true
	}
	listed := map[string]pluginapi.Permission{}
	required := map[string]bool{}
	for _, g := range (Plugin{}).Permissions() {
		for _, p := range g.Permissions {
			if p.Where == whereBot {
				listed[p.Name] = p
				required[p.Name] = required[p.Name] || g.Required
				if !manifest[p.Name] {
					t.Errorf("%s is listed but not in the manifest", p.Name)
				}
			}
		}
	}
	want := append([]string{}, m.OAuth.Scopes.Bot...)
	want = append(want, requiredScopes...)
	for s := range optionalScopes {
		want = append(want, s)
	}
	for _, s := range want {
		if p, ok := listed[s]; !ok || strings.TrimSpace(p.Why) == "" {
			t.Errorf("scope %s has no description in the permission summary", s)
		}
	}
	for _, s := range requiredScopes {
		if !required[s] {
			t.Errorf("required scope %s is not in a required group", s)
		}
	}
	for s := range optionalScopes {
		if required[s] {
			t.Errorf("optional scope %s is marked required", s)
		}
	}
	for _, s := range cleanupUserScopes {
		if cleanupUserWhy[s] == "" {
			t.Errorf("user scope %s has no description", s)
		}
	}
}

// docs/slack-setup-help.md is generated from the same data; run with
// CHATKEEPER_UPDATE_DOCS=1 to refresh it.
func TestSetupHelpDoc(t *testing.T) {
	path := filepath.Join("..", "..", "..", "docs", "slack-setup-help.md")
	got := setupHelpMarkdown()
	if os.Getenv("CHATKEEPER_UPDATE_DOCS") == "1" {
		if e := os.WriteFile(path, []byte(got), 0644); e != nil {
			t.Fatal(e)
		}
	}
	b, e := os.ReadFile(path)
	if e != nil || string(b) != got {
		t.Fatalf("%s is out of date; run CHATKEEPER_UPDATE_DOCS=1 go test ./internal/plugins/slack -run TestSetupHelpDoc", path)
	}
}

func setupHelpMarkdown() string {
	var b strings.Builder
	md := func(s string) string { return strings.ReplaceAll(s, "<", "&lt;") }
	b.WriteString("# Slack setup: permissions and step-by-step help\n\n")
	b.WriteString("<!-- Generated from internal/plugins/slack/guide.go by TestSetupHelpDoc; do not edit. -->\n\n")
	b.WriteString("The three setup screens are **Connect Slack**, **Your rule**, and **Try it**. Your rule is a sentence describing who can react, the channels, where the thread is saved and deletion after **one minute**. Save, thread file, 📥 mark and Delete start on. Choose Save only on Your rule, or turn Delete off later on the Workflow page, where every step has its own switch. The folder is changed on Settings, under Folder; Workflow Builder steps are the Slack Workflow Builder card on Settings (see [slack-workflow-steps.md](slack-workflow-steps.md)). Existing YAML schedules remain supported and can be stopped from Workflow.\n\n")
	b.WriteString("The setup wizard shows the same content: the permission summary on its first step and in Settings, and each topic below behind a **?** next to the matching button or field.\n\n")
	b.WriteString("## What ChatKeeper needs from Slack\n\n")
	for _, g := range (Plugin{}).Permissions() {
		kind := "Optional"
		if g.Required {
			kind = "Required"
		}
		b.WriteString("### " + g.Feature + " (" + kind + ")\n\n" + g.Summary + "\n\n| Permission | Where | Why |\n| --- | --- | --- |\n")
		for _, p := range g.Permissions {
			b.WriteString("| `" + p.Name + "` | " + p.Where + " | " + p.Why + " |\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("## Step-by-step help\n\n")
	topics := (Plugin{}).HelpTopics()
	for _, t := range topics {
		b.WriteString("### " + t.Title + "\n\n")
		for i, s := range t.Steps {
			b.WriteString(strconv.Itoa(i+1) + ". " + md(s) + "\n")
		}
		if len(t.Mistakes) > 0 {
			b.WriteString("\nCommon mistakes:\n\n")
			for _, s := range t.Mistakes {
				b.WriteString("- " + md(s) + "\n")
			}
		}
		b.WriteString("\n")
		for _, img := range t.Images() {
			label := ""
			if t.Illustration {
				label = " (illustration)"
			}
			b.WriteString("![" + img.Alt + label + "](../internal/plugins/slack/help/" + img.Image + ")\n\n")
		}
	}
	keys := []string{}
	for _, t := range topics {
		keys = append(keys, "`"+t.Key+"`")
	}
	sort.Strings(keys)
	b.WriteString("Help keys: " + strings.Join(keys, ", ") + ". See [internal/plugins/slack/help/README.md](../internal/plugins/slack/help/README.md) to add one.\n")
	return b.String()
}
