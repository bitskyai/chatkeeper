package web

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

type guidePlugin struct{ pluginapi.Plugin }

func (guidePlugin) Manifest() pluginapi.Manifest {
	return pluginapi.Manifest{ID: "fixture", Name: "Fixture <Chat>"}
}
func (guidePlugin) HelpTopics() []pluginapi.HelpTopic {
	return []pluginapi.HelpTopic{{Key: "k", Title: `Title <script>alert(1)</script>`, Steps: []string{`Click **Save & "Go"** then <img src=x onerror=alert(1)>`}, Mistakes: []string{"**<b>raw</b>**"}, Image: "a.png", Alt: `alt "quoted" <x>`, Illustration: true}}
}
func (guidePlugin) HelpAssets() fs.FS { return fstest.MapFS{"a.png": {Data: []byte("png")}} }
func (guidePlugin) Permissions() []pluginapi.PermissionGroup {
	return []pluginapi.PermissionGroup{{Feature: "Archive <now>", Required: true, Summary: "s", Permissions: []pluginapi.Permission{{Name: "scope:<x>", Where: "Bot", Why: "because <y>"}}, Help: []string{"k", "unknown"}}}
}

// Help text is plain text: only ** turns into <b>, everything else is escaped.
func TestHelpPopoverEscapes(t *testing.T) {
	h := newHelper(guidePlugin{})
	v := h.view("k")
	if v == nil || h.view("unknown") != nil {
		t.Fatal("unexpected view lookup")
	}
	var b bytes.Buffer
	if e := adminPages.ExecuteTemplate(&b, "help", v); e != nil {
		t.Fatal(e)
	}
	out := b.String()
	for _, bad := range []string{"<script>", "<img src=x", "<b><b>", `alt "quoted"`, "style="} {
		if strings.Contains(out, bad) {
			t.Fatalf("unescaped %q in %s", bad, out)
		}
	}
	for _, want := range []string{`<b>Save &amp; &#34;Go&#34;</b>`, `&lt;img src=x onerror=alert(1)&gt;`, `<b>&lt;b&gt;raw&lt;/b&gt;</b>`, `src="/help/fixture/a.png"`, `aria-controls="help-k-1"`, `id="help-k-1"`, `role="region"`, `aria-labelledby="help-k-1-t"`, "Illustration", "Common mistakes"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
	if d := (&helper{topics: map[string]pluginapi.HelpTopic{"workflow.confirm": {Key: "workflow.confirm"}}}).view("workflow.confirm"); d.ID != "help-workflow-confirm-1" || d.Key != "workflow.confirm" {
		t.Fatal("dotted keys need selector-safe ids", d.ID)
	}
	if v2 := h.view("k"); v2.ID == v.ID {
		t.Fatal("popover ids must be unique per page")
	}
	b.Reset()
	card := h.permissions(guidePlugin{})
	if card == nil || len(card.Groups[0].HelpViews) != 1 {
		t.Fatalf("permission card: %+v", card)
	}
	if e := adminPages.ExecuteTemplate(&b, "permissions", card); e != nil {
		t.Fatal(e)
	}
	out = b.String()
	if strings.Contains(out, "<now>") || strings.Contains(out, "<Chat>") || !strings.Contains(out, "scope:&lt;x&gt;") || !strings.Contains(out, "Required") {
		t.Fatalf("permission card not escaped: %s", out)
	}
}

func TestPluginWithoutGuideHasNoHelp(t *testing.T) {
	type bare struct{ pluginapi.Plugin }
	h := newHelper(nil)
	if h.view("k") != nil || h.permissions(bare{}) != nil {
		t.Fatal("no guide, no help")
	}
}
