package export

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

var update = flag.Bool("update", false, "rewrite golden files")

type hooks struct{}

func (hooks) Validate(context.Context, pluginapi.Snapshot) error { return nil }
func (hooks) Text(_ context.Context, m pluginapi.Message, _ map[string]pluginapi.Message) (string, error) {
	s, _ := m["text"].(string)
	return s, nil
}
func (hooks) Author(_ context.Context, u pluginapi.Message) (string, error) {
	if n, _ := u["name"].(string); n != "" {
		return n, nil
	}
	s, _ := u["id"].(string)
	return s, nil
}
func (hooks) Reactions(_ context.Context, m pluginapi.Message) ([]pluginapi.ReactionView, error) {
	if m["ts"] == "1000000000.000001" {
		return []pluginapi.ReactionView{{Name: "tv", Count: 2}}, nil
	}
	return nil, nil
}

func fixture(replies int, text string) *pluginapi.Snapshot {
	s := &pluginapi.Snapshot{
		Manifest: pluginapi.ArchiveManifest{Schema: 1, Platform: "chat", TeamID: "TFIXTURE", Channel: "CFIXTURE", RootTS: "1000000000.000001", Permalink: "https://chat.example/archives/CFIXTURE/p1000000000000001",
			Files: []pluginapi.Attachment{{ID: "FFIXTURE", Name: "notes.txt", Size: 5, SHA256: "abc", Path: "files/FFIXTURE"}}},
		Users:    map[string]pluginapi.Message{"UAFIXTURE": {"id": "UAFIXTURE", "name": "Ada"}, "UBFIXTURE": {"id": "UBFIXTURE", "name": "Bo"}},
		Messages: []pluginapi.Message{{"ts": "1000000000.000001", "user": "UAFIXTURE", "text": text}},
	}
	for i := 0; i < replies; i++ {
		u := "UBFIXTURE"
		if i%2 == 1 {
			u = "UAFIXTURE"
		}
		s.Messages = append(s.Messages, pluginapi.Message{"ts": "1000000060.00000" + string(rune('2'+i%8)), "user": u, "text": "reply " + strings.Repeat("x", 40)})
	}
	return s
}

func build(t *testing.T, s *pluginapi.Snapshot) Thread {
	t.Helper()
	th, e := Build(context.Background(), "fixture", s, hooks{}, "http://127.0.0.1:8787/view/fixture/CFIXTURE/1000000000.000001", time.Unix(1700000000, 0))
	if e != nil {
		t.Fatal(e)
	}
	return th
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if e := os.WriteFile(path, []byte(got), 0o644); e != nil {
			t.Fatal(e)
		}
	}
	want, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if string(want) != got {
		t.Fatalf("%s differs from golden (run go test ./internal/export -update):\n%s", name, got)
	}
}

func TestGoldenRenderings(t *testing.T) {
	th := build(t, fixture(2, "Deploy notes\nsecond line"))
	golden(t, "thread.json", th.JSON())
	golden(t, "thread.md", th.Markdown())
	golden(t, "thread.txt", th.Text())
	if th.Title != "Deploy notes" || th.MessageCount != 3 || strings.Join(th.ParticipantIDs(), ",") != "UAFIXTURE,UBFIXTURE" {
		t.Fatal(th.Title, th.MessageCount, th.ParticipantIDs())
	}
}

// The JSON schema documented for other tools lists every field we emit.
func TestJSONMatchesPublishedSchema(t *testing.T) {
	raw, e := os.ReadFile("../../docs/schemas/thread-export-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var schema struct {
		Properties map[string]struct {
			Items struct {
				Properties map[string]any `json:"properties"`
			} `json:"items"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if e := json.Unmarshal(raw, &schema); e != nil {
		t.Fatal(e)
	}
	th := build(t, fixture(1, "root"))
	th.Gaps, th.Truncated, th.OmittedMessages = []string{"file F: unreadable"}, true, 1
	th.Messages[0].SourceDeletedAt = "2026-01-01T00:00:00Z"
	var doc map[string]any
	_ = json.Unmarshal([]byte(th.JSON()), &doc)
	for k := range doc {
		if _, ok := schema.Properties[k]; !ok {
			t.Errorf("field %s missing from schema", k)
		}
	}
	for _, k := range schema.Required {
		if _, ok := doc[k]; !ok {
			t.Errorf("required field %s not emitted", k)
		}
	}
	for _, list := range []string{"messages", "participants", "files"} {
		for _, item := range doc[list].([]any) {
			for k := range item.(map[string]any) {
				if _, ok := schema.Properties[list].Items.Properties[k]; !ok {
					t.Errorf("%s.%s missing from schema", list, k)
				}
			}
		}
	}
	if doc["schema"] != Schema {
		t.Fatal(doc["schema"])
	}
}

func TestFitTruncatesAtMessageBoundaries(t *testing.T) {
	th := build(t, fixture(200, "root"))
	full := th.JSON()
	for _, limit := range []int{len(full), 20000, 4000, 1500} {
		for name, render := range map[string]func(Thread) string{"json": Thread.JSON, "markdown": Thread.Markdown, "text": Thread.Text} {
			out, truncated := Fit(th, limit, render)
			if len(out) > limit {
				t.Fatalf("%s: %d > %d", name, len(out), limit)
			}
			if truncated != (len(render(th)) > limit) {
				t.Fatalf("%s: truncated=%v at %d", name, truncated, limit)
			}
			if name == "json" {
				var doc Thread
				if e := json.Unmarshal([]byte(out), &doc); e != nil {
					t.Fatalf("truncated JSON invalid at %d: %v", limit, e)
				}
				if doc.Truncated != truncated || doc.OmittedMessages+len(doc.Messages) != 201 || doc.MessageCount != 201 || !doc.Messages[0].Root {
					t.Fatalf("json fit at %d: truncated=%v omitted=%d kept=%d", limit, doc.Truncated, doc.OmittedMessages, len(doc.Messages))
				}
			} else if truncated && !strings.Contains(out, "more messages were left out") {
				t.Fatalf("%s: no truncation note", name)
			}
		}
	}
}

func TestFitShortensAHugeRoot(t *testing.T) {
	th := build(t, fixture(0, strings.Repeat("é", 50000)))
	out, truncated := Fit(th, 8000, Thread.JSON)
	var doc Thread
	if !truncated || len(out) > 8000 || json.Unmarshal([]byte(out), &doc) != nil || !doc.Truncated || !strings.HasSuffix(doc.Messages[0].Text, "…") {
		t.Fatal(truncated, len(out))
	}
}
