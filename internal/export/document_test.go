package export

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// written is a platform whose text carries markup of its own and that
// provides a document rendering of it.
type written struct {
	hooks
	fail bool
}

func (w written) DocumentText(_ context.Context, m pluginapi.Message, _ map[string]pluginapi.Message) (string, string, error) {
	if w.fail {
		return "", "", errors.New("no rendering")
	}
	s, _ := m["text"].(string)
	plain := strings.NewReplacer("{b}", "", "{/b}", "", "{code}", "\n", "{/code}", "\n").Replace(s)
	md := strings.NewReplacer("{b}", "**", "{/b}", "**", "{code}", "\n\n```\n", "{/code}", "\n```\n\n").Replace(s)
	return strings.TrimSpace(md), strings.TrimSpace(plain), nil
}

// The Markdown and text renderings use the platform's document rendering;
// the JSON document keeps the text as the platform wrote it.
func TestRenderingsUseDocumentText(t *testing.T) {
	s := fixture(1, "{b}Deploy{/b} notes{code}x := 1{/code}done")
	th, e := Build(context.Background(), "fixture", s, written{}, "", time.Unix(1700000000, 0))
	if e != nil {
		t.Fatal(e)
	}
	if md := th.Markdown(); !strings.HasPrefix(md, "# Deploy notes\n") || !strings.Contains(md, "\n\n**Deploy** notes\n\n```\nx := 1\n```\n\ndone\n") || strings.Contains(md, "{b}") {
		t.Fatalf("Markdown:\n%s", md)
	}
	if txt := th.Text(); !strings.HasPrefix(txt, "Deploy notes\n") || !strings.Contains(txt, "]\nDeploy notes\nx := 1\ndone\n") || strings.Contains(txt, "{b}") || strings.Contains(txt, "**") {
		t.Fatalf("text:\n%s", txt)
	}
	var doc struct {
		Title    string
		Messages []map[string]any
	}
	if e := json.Unmarshal([]byte(th.JSON()), &doc); e != nil {
		t.Fatal(e)
	}
	if doc.Title != "{b}Deploy{/b} notes{code}x := 1{/code}done" || doc.Messages[0]["text"] != doc.Title || len(doc.Messages[0]) != len(mustFields(t, build(t, s).JSON())) {
		t.Fatalf("JSON changed: %s", th.JSON())
	}

	// A platform without the rendering, or one whose rendering fails, is
	// written from its text as before.
	for _, content := range []pluginapi.ContentHooks{hooks{}, written{fail: true}} {
		th, e := Build(context.Background(), "fixture", s, content, "", time.Unix(1700000000, 0))
		if e != nil {
			t.Fatal(e)
		}
		if !strings.Contains(th.Markdown(), "\n\n{b}Deploy{/b} notes{code}x := 1{/code}done\n") || !strings.Contains(th.Text(), "]\n{b}Deploy{/b} notes{code}x := 1{/code}done\n") {
			t.Fatalf("%T:\n%s\n%s", content, th.Markdown(), th.Text())
		}
	}
}

func mustFields(t *testing.T, doc string) map[string]any {
	t.Helper()
	var v struct{ Messages []map[string]any }
	if e := json.Unmarshal([]byte(doc), &v); e != nil || len(v.Messages) == 0 {
		t.Fatal(e)
	}
	return v.Messages[0]
}

// A Markdown rendering shortened to fit a limit stays within it, never
// falls back to the platform's markup and never leaves a code fence open.
func TestFitShortensDocumentText(t *testing.T) {
	s := fixture(0, "{b}Deploy{/b} notes{code}"+strings.Repeat("line of code\n", 200)+"{/code}done")
	th, e := Build(context.Background(), "fixture", s, written{}, "", time.Unix(1700000000, 0))
	if e != nil {
		t.Fatal(e)
	}
	for _, limit := range []int{2000, 900, 500} {
		md, cut := Fit(th, limit, Thread.Markdown)
		if !cut || len(md) > limit || strings.Contains(md, "{b}") || strings.Contains(md, "{code}") {
			t.Fatalf("limit %d: %d bytes, cut %v:\n%s", limit, len(md), cut, md)
		}
		if strings.Contains(md, "```") && strings.Count("\n"+md, "\n```")%2 != 0 {
			t.Fatalf("limit %d: a code fence is left open:\n%s", limit, md)
		}
		txt, cut := Fit(th, limit, Thread.Text)
		if !cut || len(txt) > limit || strings.Contains(txt, "{b}") || strings.Contains(txt, "```") {
			t.Fatalf("limit %d: %d bytes, cut %v:\n%s", limit, len(txt), cut, txt)
		}
	}
	for in, want := range map[string]string{
		"a\n```\ncode":           "a\n```\ncode\n```",
		"a\n```\ncode\n```\nb":   "a\n```\ncode\n```\nb",
		"a\n````\n```\ncode":     "a\n````\n```\ncode\n````",
		"no code":                "no code",
		"a `<img src=x>…":        "a `<img src=x>…`",
		"a `b` \\`c…":            "a `b` \\`c…",
		"a ``b`c…":               "a ``b`c…``",
		"a\n```\nx\n```\n```\ny": "a\n```\nx\n```\n```\ny\n```",
	} {
		if got := closeFence(in); got != want {
			t.Errorf("closeFence(%q) = %q, want %q", in, got, want)
		}
	}
}

// A decoded title is escaped once for Markdown, so its words show as typed
// and nothing in it reads as HTML or as a character reference (#124 review).
func TestMarkdownTitleEscaped(t *testing.T) {
	th := Thread{Title: "&lt;img src=x&gt; &amp;amp;", PlainTitle: "<img src=x> &amp; *a* #"}
	if md := th.Markdown(); !strings.HasPrefix(md, "# &lt;img src=x\\> \\&amp; \\*a\\* \\#\n") {
		t.Fatalf("Markdown:\n%s", md)
	}
	if txt := th.Text(); !strings.HasPrefix(txt, "<img src=x> &amp; *a* #\n") {
		t.Fatalf("text:\n%s", txt)
	}
}

// Names and files are escaped like the title.
func TestMarkdownNamesEscaped(t *testing.T) {
	const name, want = "<img src=x>![p](https://example.com/p)", `&lt;img src=x\>\!\[p\](https://example.com/p)`
	th := Thread{Participants: []Person{{Name: name}}, Messages: []Message{{Author: name, TS: "1"}}, Files: []File{{Name: name}}}
	md := th.Markdown()
	for _, line := range []string{"- Participants: " + want + "\n", "### " + want + " · 1\n", "- " + want + " (0 bytes)\n"} {
		if !strings.Contains(md, line) {
			t.Errorf("Markdown lacks %q:\n%s", line, md)
		}
	}
}
